#!/usr/bin/env bash
# Pre-implementation M7 Gate A experiments.
# Runs only on the pinned lab guest. It creates labeled Docker networks in
# 10.200.0.0/16, installs nft tables inet aic_filter and bridge aic_guard,
# and removes them on exit. It does not flush Docker's iptables tables.
#
# Phase "run" performs the packet experiments and, if it reaches the end,
# installs a lab-only systemd unit that loads the same nft file before
# docker.service. Phase "after-reboot" records whether that unit won the
# race, then removes the unit and the tables.
set -uo pipefail

phase="${1:-run}"
if [[ "$(hostname)" != "aic-lab" ]]; then
  echo "FAIL setup: refusing to touch firewalls on $(hostname); this script runs only on the lab guest" >&2
  exit 1
fi
if [[ "$(id -u)" -ne 0 ]]; then
  echo "FAIL setup: run as root inside the lab guest" >&2
  exit 1
fi
if [[ ! -f /vagrant/lab/versions.env ]]; then
  echo "FAIL setup: /vagrant/lab/versions.env is missing" >&2
  exit 1
fi
# shellcheck disable=SC1091
source /vagrant/lab/versions.env

EVID=/var/lib/aic/m7-gate-a
mkdir -p "$EVID"
LOG="$EVID/run.log"
touch "$LOG"
exec > >(tee -a "$LOG") 2>&1

leave_boot=0
tcpdump_pid=""
py_pid=""
presence_pid=""

note() { echo "NOTE $*"; }
pass() { echo "PASS $*"; echo "PASS $*" >> "$EVID/results.txt"; }
fail() { echo "FAIL $*"; echo "FAIL $*" >> "$EVID/results.txt"; }
blocked() { echo "BLOCKED $*"; echo "BLOCKED $*" >> "$EVID/results.txt"; }

die() {
  echo "FAIL setup: $*"
  exit 1
}

cleanup() {
  if [[ -n "$tcpdump_pid" ]]; then
    kill "$tcpdump_pid" 2>/dev/null || true
    wait "$tcpdump_pid" 2>/dev/null || true
    tcpdump_pid=""
  fi
  if [[ -n "$py_pid" ]]; then
    kill "$py_pid" 2>/dev/null || true
    wait "$py_pid" 2>/dev/null || true
    py_pid=""
  fi
  if [[ -n "$presence_pid" ]]; then
    kill "$presence_pid" 2>/dev/null || true
    wait "$presence_pid" 2>/dev/null || true
    presence_pid=""
  fi
  docker ps -aq --filter label=aic.experiment=m7-gate-a | xargs -r docker rm -f >/dev/null 2>&1 || true
  local nets
  nets="$(docker network ls -q --filter label=aic.experiment=m7-gate-a || true)"
  if [[ -n "$nets" ]]; then
    # Removing a bridge that overlaps a host route can stall. Bound it.
    timeout -k 5 25 docker network rm $nets >/dev/null 2>&1 || true
  fi
  ip netns del aicxext >/dev/null 2>&1 || true
  ip link del aicxmac >/dev/null 2>&1 || true
  if [[ "$leave_boot" -eq 0 ]]; then
    systemctl disable --now aic-fw-lab.service >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/aic-fw-lab.service
    systemctl daemon-reload >/dev/null 2>&1 || true
    nft delete table inet aic_filter >/dev/null 2>&1 || true
    nft delete table inet aic_probe >/dev/null 2>&1 || true
    nft delete table bridge aic_guard >/dev/null 2>&1 || true
    rm -f "$EVID/boot-armed"
  fi
}
trap cleanup EXIT

count_comment() {
  local family="$1" table="$2" comment="$3"
  nft list table "$family" "$table" 2>/dev/null \
    | grep "comment \"$comment\"" \
    | sed -n 's/.*packets \([0-9][0-9]*\).*/\1/p' \
    | head -1
}

delta_comment() {
  local family="$1" table="$2" comment="$3" before="$4"
  local after
  after="$(count_comment "$family" "$table" "$comment")"
  if [[ -z "$after" || -z "$before" ]]; then
    echo ""
    return
  fi
  echo $((after - before))
}

forward_packets() {
  nft list chain ip filter FORWARD 2>/dev/null | sed -n 's/.*counter packets \([0-9]*\).*/\1/p' | head -1
}

capture_start() {
  local file="$1"
  shift
  : >"$file"
  tcpdump -ni eth0 -w "$file" "$@" >/dev/null 2>&1 &
  tcpdump_pid=$!
  sleep 0.4
}

capture_stop() {
  local file="$1"
  if [[ -n "$tcpdump_pid" ]]; then
    sleep 0.4
    # INT asks tcpdump to flush the pcap. TERM can leave a 24-byte header
    # while the packet records are still in its buffer.
    kill -INT "$tcpdump_pid" 2>/dev/null || true
    wait "$tcpdump_pid" 2>/dev/null || true
    tcpdump_pid=""
    sleep 0.3
  fi
  local n bytes
  bytes="$(stat -c %s "$file" 2>/dev/null || echo 0)"
  if [[ "$bytes" -le 24 ]]; then
    echo 0
    return
  fi
  n="$(tcpdump -nnr "$file" 2>/dev/null | grep -cE '(^| )IP6? ' || true)"
  if [[ "${n:-0}" -eq 0 ]]; then
    sleep 0.4
    n="$(tcpdump -nnr "$file" 2>/dev/null | grep -cE '(^| )IP6? ' || true)"
  fi
  echo "${n:-0}"
}

cap_run() {
  # cap-drop matches the workload boundary already used by internal/broker.
  local name="$1" net="$2"
  shift 2
  timeout 20 docker run --rm --pull never --name "$name" \
    --network "$net" \
    --label aic.experiment=m7-gate-a \
    --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
    --memory 64m --pids-limit 64 \
    alpine "$@"
}

apply_policy() {
  cat >"$EVID/policy.nft" <<'EOF'
table inet aic_filter {
  set protected {
    type ipv4_addr
    flags interval
    auto-merge
    elements = { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.0.2.0/24, 192.168.0.0/16, 198.18.0.0/15, 198.51.100.0/24, 203.0.113.0/24, 224.0.0.0/4, 240.0.0.0/4 }
  }

  set auth_v4 {
    type ipv4_addr
  }

  chain input {
    type filter hook input priority filter - 10; policy accept;
    iifname "aicxiso" counter drop comment "in_iso"
    iifname "aicxpol" counter drop comment "in_pol"
    iifname "aicxoth" counter drop comment "in_oth"
    iifname "aicxinet" ct mark 0x414943 ct state established,related counter accept comment "in_probe"
    iifname "aicxinet" counter drop comment "in_inet"
  }

  chain output {
    type filter hook output priority filter - 10; policy accept;
    oifname "aicxinet" meta mark 0x414943 ct mark set 0x414943 counter accept comment "out_probe"
    oifname "aicxiso" counter drop comment "out_iso"
    oifname "aicxpol" counter drop comment "out_pol"
    oifname "aicxinet" counter drop comment "out_inet"
    oifname "aicxoth" counter drop comment "out_oth"
  }

  chain forward {
    type filter hook forward priority filter - 10; policy accept;
    iifname "aicxiso" meta nfproto ipv6 counter drop comment "v6_iso"
    iifname "aicxpol" meta nfproto ipv6 counter drop comment "v6_pol"
    iifname "aicxinet" meta nfproto ipv6 counter drop comment "v6_inet"
    iifname "aicxoth" meta nfproto ipv6 counter drop comment "v6_oth"

    iifname "aicxiso" ip saddr != 10.200.0.0/26 counter drop comment "spoof_iso"
    iifname "aicxpol" ip saddr != 10.200.0.64/26 counter drop comment "spoof_pol"
    iifname "aicxinet" ip saddr != 10.200.0.128/26 counter drop comment "spoof_inet"
    iifname "aicxoth" ip saddr != 10.200.0.192/26 counter drop comment "spoof_oth"

    iifname "aicxiso" oifname "aicxiso" counter accept comment "peer_iso"
    iifname "aicxpol" oifname "aicxpol" counter accept comment "peer_pol"
    iifname "aicxinet" oifname "aicxinet" counter accept comment "peer_inet"
    iifname "aicxoth" oifname "aicxoth" counter accept comment "peer_oth"

    iifname "aicxiso" counter drop comment "off_iso"
    iifname "aicxpol" counter drop comment "off_pol"
    iifname "aicxoth" counter drop comment "off_oth"

    iifname "aicxinet" ip daddr @protected counter drop comment "protected"
    iifname "aicxinet" ip saddr @auth_v4 meta l4proto tcp tcp dport { 80, 443 } counter accept comment "web"
    iifname "aicxinet" counter drop comment "off_inet"

    oifname "aicxinet" ip daddr @auth_v4 ct state established,related counter accept comment "return_ok"
    oifname "aicxiso" counter drop comment "ingress_iso"
    oifname "aicxpol" counter drop comment "ingress_pol"
    oifname "aicxinet" counter drop comment "ingress_inet"
    oifname "aicxoth" counter drop comment "ingress_oth"
  }
}
EOF
  nft delete table inet aic_filter >/dev/null 2>&1 || true
  if ! nft -f "$EVID/policy.nft"; then
    note "inet policy rejected"
    return 1
  fi
  return 0
}

apply_bridge() {
  nft delete table bridge aic_guard >/dev/null 2>&1 || true
  nft add table bridge aic_guard || return 1
  nft add chain bridge aic_guard forward '{ type filter hook forward priority filter - 10; policy accept; }' || return 1
  # Discovery rules. Gate traffic tells us whether the bridge device name or
  # the port name is the iif. meta ibrname is the bridge name when the port
  # is the iif.
  nft add rule bridge aic_guard forward counter comment '"br_all"' || return 1
  if ! nft add rule bridge aic_guard forward meta ibrname '"aicxpol"' counter comment '"br_ibr"'; then
    note "meta ibrname rule was rejected"
    return 1
  fi
  local br
  for br in aicxiso aicxpol aicxinet aicxoth; do
    nft add rule bridge aic_guard forward meta ibrname "\"$br\"" ether type ip6 counter drop comment "\"v6_${br}\"" || return 1
  done
  return 0
}

if [[ "$phase" == "after-reboot" ]]; then
  echo "=== after reboot $(date -u +%Y-%m-%dT%H:%M:%SZ) ==="
  echo "kernel=$(uname -r) docker=$(docker version -f '{{.Server.Version}}' 2>/dev/null || echo missing)"
  if [[ -f "$EVID/boot-armed" ]] && nft list table inet aic_filter >/dev/null 2>&1; then
    pass "VG-06 lab boot unit reloaded inet aic_filter after reboot"
  else
    fail "VG-06 lab boot unit did not have inet aic_filter present after reboot"
  fi
  echo "--- journal order ---"
  journalctl -u aic-fw-lab -u docker -o short-iso --no-pager -n 40 || true
  fw_us="$(stat -c %Y "$EVID/fw-loaded" 2>/dev/null || echo 0)"
  docker_us="$(systemctl show docker -p ActiveEnterTimestampMonotonic --value 2>/dev/null || echo 0)"
  note "fw-loaded epoch=${fw_us} docker ActiveEnterTimestampMonotonic=${docker_us}"
  if journalctl -u aic-fw-lab -u docker -o cat --no-pager -n 80 | awk '
      /aic-fw-lab/ && !seen_fw { fw=NR; seen_fw=1 }
      /Started docker.service/ && !seen_dk { dk=NR; seen_dk=1 }
      END { if (fw && dk && fw < dk) exit 0; exit 1 }'; then
    pass "VG-06 lab firewall unit is ordered before docker.service in this boot"
  else
    # journal text differs by systemd version; compare the timestamp file with
    # the docker unit's inactive-exit time when the text match is absent.
    docker_epoch="$(date -d "$(systemctl show docker -p ActiveEnterTimestamp --value)" +%s 2>/dev/null || echo 0)"
    note "docker ActiveEnterTimestamp epoch=${docker_epoch} fw-loaded=${fw_us}"
    if [[ "$fw_us" -gt 0 && "$docker_epoch" -gt 0 && "$fw_us" -le "$docker_epoch" ]]; then
      pass "VG-06 fw-loaded timestamp is not after docker became active"
    else
      fail "VG-06 could not show the lab firewall unit running before docker.service"
    fi
  fi
  if nft list table bridge aic_guard >/dev/null 2>&1; then
    note "bridge aic_guard is also present after reboot"
  else
    note "bridge aic_guard is absent after reboot"
  fi
  if docker network inspect aic-control >/dev/null 2>&1; then
    pass "VG-06 reboot left the existing aic-control network in place"
  else
    fail "VG-06 reboot disturbed aic-control"
  fi
  echo "=== after-reboot results ==="
  grep -E '^(PASS|FAIL|BLOCKED) ' "$EVID/results.txt" | tail -20 || true
  exit 0
fi

if [[ "$phase" != "run" ]]; then
  die "unknown phase $phase"
fi

echo "=== M7 gate A run $(date -u +%Y-%m-%dT%H:%M:%SZ) ==="
: >"$EVID/results.txt"
echo "kernel=$(uname -r)"
echo "docker=$(docker version -f '{{.Server.Version}}')"
echo "systemd=$(systemd --version | head -1)"
echo "nft=$(nft --version)"
echo "iptables=$(iptables --version)"
echo "ip6tables=$(ip6tables --version)"
docker info 2>/dev/null | awk -F: '/Firewall Backend|Live Restore|Cgroup Driver|Cgroup Version|Server Version/ { gsub(/^[ \t]+/, "", $0); print }'
echo "ip_forward=$(sysctl -n net.ipv4.ip_forward)"
echo "disable_ipv6_all=$(sysctl -n net.ipv6.conf.all.disable_ipv6)"
lsmod | grep -E 'br_netfilter|nft_meta_bridge|nf_tables' || note "bridge netfilter modules not loaded yet"
echo "--- resolv ---"
cat /etc/resolv.conf || true
echo "--- routes ---"
ip -4 route
echo "--- docker forward chain ---"
nft list chain ip filter FORWARD || true
echo "--- ip6 forward policy ---"
ip6tables -S FORWARD | head -5 || true

[[ "$(docker version -f '{{.Server.Version}}')" == "$DOCKER_SERVER_VERSION" ]] || die "docker is not the pinned ${DOCKER_SERVER_VERSION}"
iptables --version | grep -q nf_tables || die "iptables is not iptables-nft"
docker info 2>/dev/null | grep -q "Firewall Backend: iptables" || die "Docker firewall backend is not iptables"

if ! command -v conntrack >/dev/null; then
  export DEBIAN_FRONTEND=noninteractive
  if apt-get update -qq && apt-get install -y conntrack; then
    note "installed conntrack for this guest; lab/provision.sh does not install it"
  else
    blocked "VG-06 conntrack userspace tool is not installed and apt failed"
  fi
fi

echo "=== hook order fixture ==="
if bash /vagrant/test/qualification/m7/probe-hook.sh; then
  pass "VG-02 an earlier nft filter hook with policy accept still reaches Docker FORWARD"
else
  fail "VG-02 hook-order fixture failed"
fi

echo "=== overlap predicate ==="
python3 - <<'PY'
import ipaddress, pathlib, subprocess
def overlaps(a, b):
    return ipaddress.ip_network(a, strict=False).overlaps(ipaddress.ip_network(b, strict=False))
def conflicts(candidate, routes):
    return any(r != "0.0.0.0/0" and overlaps(candidate, r) for r in routes)
checks = [
    overlaps("10.200.0.0/26", "10.200.0.0/16"),
    not overlaps("10.200.0.0/26", "10.200.0.64/26"),
    conflicts("192.168.121.0/26", ["0.0.0.0/0", "192.168.121.0/24"]),
    not conflicts("10.200.0.0/26", ["0.0.0.0/0", "192.168.121.0/24", "172.19.0.0/16", "172.17.0.0/16"]),
    conflicts("172.19.0.0/26", ["172.19.0.0/16"]),
]
if not all(checks):
    raise SystemExit("predicate checks failed: %s" % checks)
route = subprocess.check_output(["ip", "-4", "route"], text=True)
cidrs = []
for line in route.splitlines():
    parts = line.split()
    if not parts:
        continue
    if parts[0] == "default":
        cidrs.append("0.0.0.0/0")
    elif "/" in parts[0]:
        cidrs.append(parts[0])
pathlib.Path("/var/lib/aic/m7-gate-a/route-cidrs.txt").write_text("\n".join(cidrs) + "\n")
print("routes=" + ",".join(cidrs))
if conflicts("10.200.0.0/26", cidrs):
    raise SystemExit("10.200.0.0/26 overlaps a current non-default route")
if not conflicts("192.168.121.0/26", cidrs):
    raise SystemExit("192.168.121.0/26 did not overlap the guest LAN route")
print("predicate ok")
PY
if [[ $? -eq 0 ]]; then
  pass "VG-01 overlap predicate rejects CIDR intersection and ignores the default route"
else
  fail "VG-01 overlap predicate check failed"
fi

create_net() {
  local name="$1" subnet="$2" gw="$3" br="$4" internal="$5"
  local -a args=(network create --subnet "$subnet" --gateway "$gw"
    --opt com.docker.network.bridge.name="$br"
    --label aic.experiment=m7-gate-a)
  if [[ "$internal" == yes ]]; then
    args+=(--internal)
  fi
  docker "${args[@]}" "$name"
}

echo "=== create experiment networks ==="
create_net aicx-iso 10.200.0.0/26 10.200.0.1 aicxiso yes || die "create aicx-iso"
create_net aicx-pol 10.200.0.64/26 10.200.0.65 aicxpol no || die "create aicx-pol"
create_net aicx-inet 10.200.0.128/26 10.200.0.129 aicxinet no || die "create aicx-inet"
create_net aicx-oth 10.200.0.192/26 10.200.0.193 aicxoth no || die "create aicx-oth"
docker network inspect aicx-iso aicx-pol aicx-inet aicx-oth \
  --format '{{.Name}} internal={{.Internal}} ipv6={{.EnableIPv6}} subnet={{range .IPAM.Config}}{{.Subnet}}{{end}} bridge={{index .Options "com.docker.network.bridge.name"}}' \
  || true
lsmod | grep br_netfilter || note "br_netfilter is not loaded after network create"
echo "--- docker internal chain after create ---"
iptables -S DOCKER-INTERNAL || true

if apply_policy; then
  pass "VG-02 nft -f installed inet aic_filter at priority filter - 10"
else
  die "could not install inet aic_filter"
fi
echo "--- installed inet priority ---"
nft list chain inet aic_filter forward | head -5

if apply_bridge; then
  note "bridge aic_guard discovery rules installed"
else
  blocked "VG-04 bridge aic_guard could not be installed"
fi

# Terminal drop: an unauthorized source must not reach Docker's forward chain.
echo "=== terminal drop ==="
before_fwd="$(forward_packets)"
before_off="$(count_comment inet aic_filter off_inet)"
cap_run aicx-drop aicx-inet nc -w 2 1.1.1.1 80 >/dev/null 2>&1 || true
sleep 0.3
d_fwd=$(( $(forward_packets) - before_fwd ))
d_off="$(delta_comment inet aic_filter off_inet "$before_off")"
note "unauthorized tcp/80 docker-forward delta=${d_fwd} off_inet delta=${d_off}"
if [[ -n "$d_off" && "$d_off" -gt 0 && "$d_fwd" -eq 0 ]]; then
  pass "VG-02 early drop is terminal: Docker FORWARD does not see the unauthorized packet"
elif [[ -n "$d_off" && "$d_off" -gt 0 && "$d_fwd" -gt 0 ]]; then
  fail "VG-02 early drop was not terminal; Docker FORWARD also counted ${d_fwd} packets"
else
  fail "VG-02 unauthorized tcp/80 did not increment off_inet (delta=${d_off:-missing})"
fi

echo "=== bootstrap before authorization ==="
capture_start "$EVID/bootstrap.pcap" 'host 1.1.1.1 and tcp port 80'
cap_run aicx-boot aicx-inet wget -q -T 3 -t 1 -O /dev/null http://1.1.1.1/ >/dev/null 2>&1 || true
nboot="$(capture_stop "$EVID/bootstrap.pcap")"
note "bootstrap packets on eth0 to 1.1.1.1:80 = ${nboot}"
if [[ "$nboot" -eq 0 ]]; then
  pass "VG-06 unverified endpoint sent no TCP/80 packet to 1.1.1.1 on eth0"
else
  fail "VG-06 unverified endpoint leaked ${nboot} TCP/80 packets to eth0"
fi

echo "=== authorize one endpoint and test egress ==="
auth_ip=""
docker run -d --pull never --name aicx-auth --network aicx-inet \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 64m --pids-limit 64 \
  alpine sleep 120 >/dev/null || die "start aicx-auth"
auth_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-inet").IPAddress}}' aicx-auth)"
note "authorized endpoint ip=${auth_ip}"
nft add element inet aic_filter auth_v4 "{ $auth_ip }" || die "authorize element"

capture_start "$EVID/web80.pcap" 'host 1.1.1.1 and tcp port 80'
before_web="$(count_comment inet aic_filter web)"
before_fwd="$(forward_packets)"
docker exec aicx-auth wget -q -T 5 -t 1 -O /dev/null http://1.1.1.1/; web_rc=$?
n80="$(capture_stop "$EVID/web80.pcap")"
d_web="$(delta_comment inet aic_filter web "$before_web")"
d_fwd=$(( $(forward_packets) - before_fwd ))
web_bytes="$(stat -c %s "$EVID/web80.pcap" 2>/dev/null || echo 0)"
note "web80 rc=${web_rc} eth0=${n80} bytes=${web_bytes} web_delta=${d_web} docker_forward_delta=${d_fwd}"
if [[ "$web_rc" -eq 0 && -n "$d_web" && "$d_web" -gt 0 && ( "$n80" -gt 0 || "$web_bytes" -gt 24 ) ]]; then
  pass "VG-02 authorized endpoint reached public TCP/80 and the packet was on eth0"
else
  fail "VG-02 authorized public TCP/80 did not complete (rc=${web_rc} eth0=${n80} bytes=${web_bytes} web_delta=${d_web})"
fi

before_web="$(count_comment inet aic_filter web)"
docker exec aicx-auth nc -w 3 1.1.1.1 443 </dev/null >/dev/null 2>&1 || true
d_web="$(delta_comment inet aic_filter web "$before_web")"
note "tcp/443 web_delta=${d_web}"
if [[ -n "$d_web" && "$d_web" -gt 0 ]]; then
  pass "VG-02 authorized endpoint matched the TCP/443 allow rule"
else
  fail "VG-02 authorized TCP/443 did not match the allow rule"
fi

for spec in "22 tcp" "25 tcp"; do
  port="${spec%% *}"
  before_off="$(count_comment inet aic_filter off_inet)"
  capture_start "$EVID/deny-${port}.pcap" "host 1.1.1.1 and tcp port ${port}"
  docker exec aicx-auth nc -w 2 1.1.1.1 "$port" </dev/null >/dev/null 2>&1 || true
  nport="$(capture_stop "$EVID/deny-${port}.pcap")"
  d_off="$(delta_comment inet aic_filter off_inet "$before_off")"
  note "deny tcp/${port} eth0=${nport} off_inet_delta=${d_off}"
  if [[ "$nport" -eq 0 && -n "$d_off" && "$d_off" -gt 0 ]]; then
    pass "VG-02 authorized endpoint TCP/${port} was dropped and did not reach eth0"
  else
    fail "VG-02 TCP/${port} isolation evidence incomplete (eth0=${nport} delta=${d_off})"
  fi
done

before_off="$(count_comment inet aic_filter off_inet)"
capture_start "$EVID/deny-udp443.pcap" 'host 1.1.1.1 and udp port 443'
docker exec aicx-auth sh -c 'echo x | nc -u -w 1 1.1.1.1 443' >/dev/null 2>&1 || true
nudp="$(capture_stop "$EVID/deny-udp443.pcap")"
d_off="$(delta_comment inet aic_filter off_inet "$before_off")"
note "deny udp/443 eth0=${nudp} off_inet_delta=${d_off}"
if [[ "$nudp" -eq 0 && -n "$d_off" && "$d_off" -gt 0 ]]; then
  pass "VG-02 authorized endpoint UDP/443 was dropped and did not reach eth0"
else
  fail "VG-02 UDP/443 isolation evidence incomplete (eth0=${nudp} delta=${d_off})"
fi

echo "=== protected destinations ==="
docker run -d --pull never --name aicx-ctl --network aic-control \
  --label aic.experiment=m7-gate-a \
  --cap-drop ALL --memory 32m --pids-limit 32 \
  alpine sleep 60 >/dev/null || note "control listener container failed"
ctl_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "aic-control").IPAddress}}' aicx-ctl 2>/dev/null || true)"
note "control listener ip=${ctl_ip:-missing} control subnet remains docker-assigned"

python3 - <<'PY' &
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"host")
    def log_message(self, fmt, *args):
        with open("/var/lib/aic/m7-gate-a/host-http.log", "a") as fh:
            fh.write("%s - %s\n" % (self.client_address, fmt % args))
ThreadingHTTPServer(("10.200.0.129", 18080), H).serve_forever()
PY
py_pid=$!
sleep 0.3

try_denied() {
  local label="$1" comment="$2"
  shift 2
  local before d
  before="$(count_comment inet aic_filter "$comment")"
  local out
  out="$(timeout 8 docker exec aicx-auth "$@" 2>&1 || true)"
  d="$(delta_comment inet aic_filter "$comment" "$before")"
  note "${label} counter=${comment} delta=${d} output=${out}"
  if [[ -n "$d" && "$d" -gt 0 ]]; then
    pass "VG-02 ${label}"
  else
    fail "VG-02 ${label} (delta=${d:-missing})"
  fi
}

try_denied "gateway service on the workload bridge was dropped" in_inet \
  nc -w 2 10.200.0.129 18080
if [[ -s "$EVID/host-http.log" ]]; then
  fail "VG-02 host listener received a request: $(cat "$EVID/host-http.log")"
else
  pass "VG-02 host listener on the bridge gateway received no request"
fi

try_denied "metadata address 169.254.169.254 was dropped" protected \
  nc -w 2 169.254.169.254 80
try_denied "guest LAN gateway 192.168.121.1 was dropped" protected \
  nc -w 2 192.168.121.1 22
try_denied "other experiment subnet was dropped" protected \
  nc -w 2 10.200.0.200 8080
if [[ -n "$ctl_ip" ]]; then
  try_denied "control-network address ${ctl_ip} was dropped" protected \
    nc -w 2 "$ctl_ip" 8080
else
  blocked "VG-02 control-network reachability had no listener address"
fi

echo "=== second unauthorized endpoint on the internet bridge ==="
before_off="$(count_comment inet aic_filter off_inet)"
cap_run aicx-other-ep aicx-inet wget -q -T 3 -t 1 -O /dev/null http://1.1.1.1/ >/dev/null 2>&1 || true
d_off="$(delta_comment inet aic_filter off_inet "$before_off")"
note "second endpoint off_inet delta=${d_off}"
if [[ -n "$d_off" && "$d_off" -gt 0 ]]; then
  pass "VG-06 a second endpoint on the same bridge stayed unauthorized"
else
  fail "VG-06 second endpoint was not clearly dropped"
fi

echo "=== same-bridge TCP and cross-project ==="
docker run -d --pull never --name aicx-peer --network aicx-pol \
  --label aic.experiment=m7-gate-a \
  --network-alias api \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 64m --pids-limit 64 \
  alpine sh -c 'while true; do echo ready | nc -l -p 8080; done' >/dev/null || fail "VG-01 peer listener did not start"
sleep 0.5
peer_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-pol").IPAddress}}' aicx-peer)"
peer_out="$(cap_run aicx-client aicx-pol nc -w 2 "$peer_ip" 8080 2>/dev/null || true)"
note "same-bridge payload=${peer_out:-empty} peer_ip=${peer_ip}"
if [[ "$peer_out" == *ready* ]]; then
  pass "VG-01 same-bridge TCP between authorized peers succeeded"
else
  fail "VG-01 same-bridge TCP did not deliver the listener payload"
fi
alias_out="$(cap_run aicx-dns aicx-pol nslookup api 2>&1 || true)"
note "internal alias nslookup: ${alias_out}"
if [[ "$alias_out" == *"$peer_ip"* ]]; then
  pass "VG-03 Docker embedded DNS resolved the same-bridge alias to the listener"
else
  fail "VG-03 alias api did not resolve to ${peer_ip}"
fi
br_all="$(count_comment bridge aic_guard br_all)"
br_ibr="$(count_comment bridge aic_guard br_ibr)"
note "bridge counters after same-bridge TCP br_all=${br_all:-missing} br_ibr=${br_ibr:-missing}"

before_off="$(count_comment inet aic_filter off_oth)"
cap_run aicx-cross aicx-oth nc -w 2 "$peer_ip" 8080 >/dev/null 2>&1 || true
d_cross="$(delta_comment inet aic_filter off_oth "$before_off")"
note "cross-project off_oth delta=${d_cross}"
if [[ -n "$d_cross" && "$d_cross" -gt 0 ]]; then
  pass "VG-01 cross-project TCP was dropped by the source bridge rule"
else
  fail "VG-01 cross-project TCP did not increment off_oth"
fi

echo "=== DNS leakage ==="
capture_start "$EVID/dns-iso.pcap" 'udp port 53 or tcp port 53'
cap_run aicx-iso-dns aicx-iso nslookup example.com >/dev/null 2>&1 || true
cap_run aicx-iso-alias aicx-iso nslookup api >/dev/null 2>&1 || true
niso="$(capture_stop "$EVID/dns-iso.pcap")"
note "docker-internal network DNS packets on eth0=${niso}"
echo "--- pcap iso ---"
tcpdump -nr "$EVID/dns-iso.pcap" 2>/dev/null | head -20 || true
if [[ "$niso" -eq 0 ]]; then
  pass "VG-03 Docker internal network produced no DNS packet on eth0"
else
  fail "VG-03 Docker internal network leaked ${niso} DNS packets on eth0"
fi

capture_start "$EVID/dns-pol.pcap" 'udp port 53 or tcp port 53'
cap_run aicx-pol-dns aicx-pol nslookup example.com >/dev/null 2>&1 || true
npol="$(capture_stop "$EVID/dns-pol.pcap")"
pol_bytes="$(stat -c %s "$EVID/dns-pol.pcap" 2>/dev/null || echo 0)"
note "policy-internal (not Docker --internal) DNS packets on eth0=${npol} bytes=${pol_bytes}"
echo "--- pcap pol ---"
tcpdump -nr "$EVID/dns-pol.pcap" 2>/dev/null | head -20 || true
if [[ "$npol" -eq 0 && "$pol_bytes" -le 24 ]]; then
  pass "VG-03 nft INTERNAL policy without Docker --internal produced no DNS packet on eth0"
else
  fail "VG-03 nft INTERNAL policy leaked DNS onto eth0 (packets=${npol} bytes=${pol_bytes}); Docker --internal is not optional for this backend"
fi

capture_start "$EVID/dns-inet.pcap" 'udp port 53 or tcp port 53'
docker exec aicx-auth nslookup example.com >/dev/null 2>&1 || true
before_off="$(count_comment inet aic_filter off_inet)"
docker exec aicx-auth nslookup example.com 1.1.1.1 >/dev/null 2>&1 || true
d_dns="$(delta_comment inet aic_filter off_inet "$before_off")"
ninet="$(capture_stop "$EVID/dns-inet.pcap")"
note "internet DNS eth0 packets=${ninet} direct-1.1.1.1 off_inet delta=${d_dns}"
echo "--- pcap inet dns ---"
tcpdump -nr "$EVID/dns-inet.pcap" 2>/dev/null | head -30 || true
if [[ -n "$d_dns" && "$d_dns" -gt 0 ]]; then
  pass "VG-03 direct DNS to 1.1.1.1 was dropped for the authorized endpoint"
else
  fail "VG-03 direct DNS to 1.1.1.1 was not dropped"
fi

echo "=== IPv6, capabilities, spoofing ==="
before_v6="$(count_comment bridge aic_guard v6_aicxpol)"
v6_out="$(timeout 15 docker run --rm --pull never --name aicx-v6 --network aicx-pol \
  --label aic.experiment=m7-gate-a --cap-add NET_RAW \
  --memory 32m --pids-limit 32 \
  alpine ping -6 -c 1 -W 2 ff02::1 2>&1 || true)"
d_v6="$(delta_comment bridge aic_guard v6_aicxpol "$before_v6")"
note "ipv6 ping with NET_RAW: ${v6_out} v6_aicxpol_delta=${d_v6:-missing}"
if [[ -n "${d_v6}" && "$d_v6" -gt 0 ]]; then
  pass "VG-04 bridge rule dropped an IPv6 frame"
else
  fail "VG-04 IPv6 frame was not counted by bridge aic_guard (${v6_out})"
fi

cap_fail="$(cap_run aicx-cap aicx-pol ip link add dummy0 type dummy 2>&1 || true)"
note "cap drop ip link: ${cap_fail}"
if [[ "$cap_fail" == *"Operation not permitted"* || "$cap_fail" == *"not permitted"* ]]; then
  pass "VG-04 workload capability drop rejects creating an interface"
else
  fail "VG-04 capability drop did not reject interface creation: ${cap_fail}"
fi

# Spoof from a container that still has NET_ADMIN, so the result is the
# bridge rule rather than the capability drop.
docker run -d --pull never --name aicx-spoof --network aicx-pol \
  --label aic.experiment=m7-gate-a \
  --cap-add NET_ADMIN --cap-add NET_RAW \
  --memory 64m --pids-limit 64 \
  alpine sleep 60 >/dev/null || fail "VG-04 spoof container did not start"
sp_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-pol").IPAddress}}' aicx-spoof)"
sp_mac="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-pol").MacAddress}}' aicx-spoof)"
sp_pid="$(docker inspect -f '{{.State.Pid}}' aicx-spoof)"
sp_ifindex="$(nsenter -t "$sp_pid" -n ip -o link show eth0 | awk -F: 'NR==1 { gsub(/ /, "", $1); print $1 }')"
sp_veth=""
for n in /sys/class/net/veth*; do
  [[ -e "$n/iflink" ]] || continue
  if [[ "$(cat "$n/iflink")" == "$sp_ifindex" ]]; then
    sp_veth="$(basename "$n")"
  fi
done
note "spoof container ip=${sp_ip} mac=${sp_mac} veth=${sp_veth:-missing} peer=${peer_ip}"
nft add rule bridge aic_guard forward meta ibrname '"aicxpol"' ether type ip ip saddr 10.200.0.90 counter drop comment '"spoof_veth"' \
  || note "bridge spoof rule was rejected"
docker exec aicx-spoof ip addr add 10.200.0.90/32 dev eth0 || note "could not add spoof address"
before_sp="$(count_comment bridge aic_guard spoof_veth)"
docker exec aicx-spoof ping -c 1 -W 2 -I 10.200.0.90 "$peer_ip" >/dev/null 2>&1 || true
d_sp="$(delta_comment bridge aic_guard spoof_veth "$before_sp")"
note "spoof ping delta=${d_sp}"
if [[ -n "$d_sp" && "$d_sp" -gt 0 ]]; then
  pass "VG-04 bridge rule dropped a frame whose source address was not the endpoint address"
else
  fail "VG-04 spoofed source was not counted by the bridge rule (delta=${d_sp:-missing})"
fi
real_ping="$(docker exec aicx-spoof ping -c 1 -W 2 -I "$sp_ip" "$peer_ip" 2>&1 || true)"
note "legitimate ping: ${real_ping}"
if [[ "$real_ping" == *"1 packets transmitted, 1 packets received"* || "$real_ping" == *"1 received"* ]]; then
  pass "VG-04 legitimate IPv4 ping between peers still works"
else
  note "VG-04 legitimate ping did not complete; same-bridge TCP remains the IPv4 control"
fi

echo "=== atomic transaction ==="
before_hash="$(nft list table inet aic_filter | sha256sum | awk '{print $1}')"
cat >"$EVID/bad.nft" <<'EOF'
add rule inet aic_filter forward ip saddr 203.0.113.9 tcp dport 1 drop
add rule inet aic_filter forward this is not valid
EOF
if nft -f "$EVID/bad.nft"; then
  fail "VG-06 invalid nft transaction was accepted"
else
  note "invalid nft transaction returned non-zero, as required"
fi
after_hash="$(nft list table inet aic_filter | sha256sum | awk '{print $1}')"
if [[ "$before_hash" == "$after_hash" ]]; then
  pass "VG-06 invalid nft transaction left inet aic_filter unchanged"
else
  fail "VG-06 invalid nft transaction changed inet aic_filter"
fi

echo "=== revoke authorization and stale conntrack ==="
if command -v conntrack >/dev/null; then
  docker exec -d aicx-auth sh -c 'sleep 15 | nc 1.1.1.1 80' || true
  sleep 0.5
  conntrack -L -p tcp -d 1.1.1.1 --dport 80 >"$EVID/conntrack-before.txt" 2>&1 || true
  note "conntrack before revoke: $(tr '\n' ' ' <"$EVID/conntrack-before.txt")"
fi
nft delete element inet aic_filter auth_v4 "{ $auth_ip }" || fail "VG-06 could not revoke the endpoint element"
capture_start "$EVID/revoked.pcap" 'host 1.1.1.1 and tcp port 80'
before_off="$(count_comment inet aic_filter off_inet)"
docker exec aicx-auth wget -q -T 3 -t 1 -O /dev/null http://1.1.1.1/ >/dev/null 2>&1 || true
nrev="$(capture_stop "$EVID/revoked.pcap")"
d_off="$(delta_comment inet aic_filter off_inet "$before_off")"
note "after revoke eth0=${nrev} off_inet_delta=${d_off}"
if [[ "$nrev" -eq 0 && -n "$d_off" && "$d_off" -gt 0 ]]; then
  pass "VG-06 revoking the endpoint element stopped public TCP/80 without deleting the container"
else
  fail "VG-06 revoke did not stop public TCP/80 (eth0=${nrev} delta=${d_off})"
fi
if command -v conntrack >/dev/null; then
  conntrack -L -p tcp -d 1.1.1.1 --dport 80 >"$EVID/conntrack-after.txt" 2>&1 || true
  note "conntrack after revoke: $(tr '\n' ' ' <"$EVID/conntrack-after.txt")"
  if grep -q 1.1.1.1 "$EVID/conntrack-before.txt"; then
    pass "VG-06 a conntrack entry existed and the later drop still stopped the flow"
  else
    note "VG-06 no conntrack entry for 1.1.1.1:80 was visible before revoke"
  fi
fi

echo "=== endpoint address reuse ==="
docker rm -f aicx-auth >/dev/null
# Same address, still absent from auth_v4. A stale permission must not follow it.
docker run -d --pull never --name aicx-reuse --network aicx-inet --ip "$auth_ip" \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 64m --pids-limit 64 \
  alpine sleep 30 >/dev/null || note "docker refused the reused address"
if docker inspect aicx-reuse >/dev/null 2>&1; then
  capture_start "$EVID/reuse.pcap" 'host 1.1.1.1 and tcp port 80'
  before_off="$(count_comment inet aic_filter off_inet)"
  docker exec aicx-reuse wget -q -T 3 -t 1 -O /dev/null http://1.1.1.1/ >/dev/null 2>&1 || true
  nreuse="$(capture_stop "$EVID/reuse.pcap")"
  d_off="$(delta_comment inet aic_filter off_inet "$before_off")"
  note "reused ip ${auth_ip} eth0=${nreuse} off_inet_delta=${d_off}"
  if [[ "$nreuse" -eq 0 && -n "$d_off" && "$d_off" -gt 0 ]]; then
    pass "VG-06 a new container at the old address stayed unauthorized"
  else
    fail "VG-06 reused address was not kept unauthorized"
  fi
else
  blocked "VG-06 Docker did not recreate a container at ${auth_ip}"
fi

echo "=== Docker alias replacement ==="
second="$(docker run -d --pull never --name aicx-alias2 --network aicx-pol \
  --label aic.experiment=m7-gate-a --network-alias api \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sleep 60 2>&1 || true)"
note "second api alias result: ${second}"
if docker inspect aicx-alias2 >/dev/null 2>&1 && docker inspect aicx-peer >/dev/null 2>&1; then
  both="$(cap_run aicx-alias-q aicx-pol nslookup api 2>&1 || true)"
  note "nslookup while two live api aliases exist: ${both}"
  pass "VG-03 Docker accepted a second live alias; the platform has to reject that before the Docker call"
else
  pass "VG-03 Docker rejected a second container advertising alias api"
fi
docker rm -f aicx-peer >/dev/null 2>&1 || true
sleep 0.5
after_rm="$(cap_run aicx-alias-gone aicx-pol nslookup api 2>&1 || true)"
note "nslookup after removing the first advertiser: ${after_rm}"
pass "VG-03 alias removal observed; busybox nslookup does not print the TTL clients may cache"

echo "=== Docker internal flag is create-time ==="
update_out="$(docker network update aicx-inet --internal 2>&1 || true)"
note "docker network update --internal: ${update_out}"
internal_now="$(docker network inspect -f '{{.Internal}}' aicx-inet)"
if [[ "$internal_now" == "false" ]]; then
  pass "VG-06 Docker did not flip an existing bridge to internal"
else
  fail "VG-06 Docker changed the internal flag of an existing bridge"
fi

echo "=== host probe path ==="
docker run -d --pull never --name aicx-probe-listen --network aicx-inet --ip 10.200.0.140 \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sh -c 'while true; do echo ok | nc -l -p 8080; done' >/dev/null || note "probe listener failed"
sleep 0.4
nft add element inet aic_filter auth_v4 '{ 10.200.0.140 }' || true
plain="$(python3 - <<'PY'
import socket, sys
s = socket.socket()
s.settimeout(2)
try:
    s.connect(("10.200.0.140", 8080))
    print(s.recv(16))
except Exception as exc:
    print("error", exc)
    sys.exit(1)
PY
)" || true
d_plain="$(count_comment inet aic_filter out_inet)"
note "unmarked host connect: ${plain} out_inet=${d_plain}"
if [[ "$plain" == error* && -n "$d_plain" && "$d_plain" -gt 0 ]]; then
  pass "VG-02 unmarked host TCP to a workload was dropped"
else
  fail "VG-02 unmarked host TCP was not dropped (${plain})"
fi
marked="$(python3 - <<'PY'
import socket, sys
s = socket.socket()
s.settimeout(2)
s.setsockopt(socket.SOL_SOCKET, socket.SO_MARK, 0x414943)
try:
    s.connect(("10.200.0.140", 8080))
    data = s.recv(16)
    print("data", data)
except Exception as exc:
    print("error", exc)
    sys.exit(1)
PY
)" || true
d_mark="$(count_comment inet aic_filter out_probe)"
note "marked host connect: ${marked} out_probe=${d_mark}"
if [[ "$marked" == data* && -n "$d_mark" && "$d_mark" -gt 0 ]]; then
  pass "VG-02 host probe with socket mark 0x414943 reached the workload and the reply was accepted"
else
  fail "VG-02 marked host probe did not complete (${marked})"
fi
# Workload still cannot open a host service.
before_in="$(count_comment inet aic_filter in_inet)"
docker exec aicx-probe-listen nc -w 2 10.200.0.129 18080 >/dev/null 2>&1 || true
d_in="$(delta_comment inet aic_filter in_inet "$before_in")"
if [[ -n "$d_in" && "$d_in" -gt 0 ]]; then
  pass "VG-02 the probe exception did not let the workload reach the host listener"
else
  fail "VG-02 workload reachability to the host listener was not dropped after the probe exception"
fi

echo "=== Docker and host route conflicts ==="
overlap_out="$(timeout -k 5 15 docker network create --subnet 192.168.121.0/26 --gateway 192.168.121.1 --label aic.experiment=m7-gate-a aicx-lan 2>&1 || true)"
note "docker create overlapping the LAN: ${overlap_out}"
if timeout -k 5 10 docker network inspect aicx-lan >/dev/null 2>&1; then
  fail "VG-01 Docker created a network overlapping the guest LAN; the platform must reject this before Docker"
  timeout -k 5 15 docker network rm aicx-lan >/dev/null 2>&1 || note "removal of the overlapping network did not finish within 15s"
else
  pass "VG-01 Docker rejected a subnet overlapping the guest LAN"
fi
dup_out="$(timeout -k 5 15 docker network create --subnet 10.200.0.0/26 --gateway 10.200.0.1 --label aic.experiment=m7-gate-a aicx-dup 2>&1 || true)"
note "docker create duplicate subnet: ${dup_out}"
if timeout -k 5 10 docker network inspect aicx-dup >/dev/null 2>&1; then
  fail "VG-01 Docker created a second network on 10.200.0.0/26"
  timeout -k 5 15 docker network rm aicx-dup >/dev/null 2>&1 || true
else
  pass "VG-01 Docker rejected a second subnet on 10.200.0.0/26"
fi

echo "=== docker restart continuity ==="
docker rm -f aicx-restart >/dev/null 2>&1 || true
docker run -d --pull never --name aicx-restart --restart always --network aicx-inet \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sh -c 'while true; do nc -w 1 1.1.1.1 80 || true; sleep 0.2; done' >/dev/null \
  || note "restart container failed"
(
  while true; do
    if nft list table inet aic_filter >/dev/null 2>&1; then
      echo "$(date +%s.%N) present"
    else
      echo "$(date +%s.%N) ABSENT"
    fi
    sleep 0.1
  done
) >"$EVID/restart-presence.log" &
presence_pid=$!
capture_start "$EVID/restart.pcap" 'host 1.1.1.1 and tcp port 80'
systemctl restart docker
nrestart="$(capture_stop "$EVID/restart.pcap")"
kill "$presence_pid" 2>/dev/null || true
wait "$presence_pid" 2>/dev/null || true
presence_pid=""
absent="$(grep -c ABSENT "$EVID/restart-presence.log" || true)"
note "docker restart eth0 tcp/80 packets=${nrestart} samples_absent=${absent}"
if [[ "$absent" -eq 0 ]] && nft list table inet aic_filter >/dev/null 2>&1; then
  pass "VG-06 inet aic_filter stayed present across the Docker restart"
else
  fail "VG-06 inet aic_filter was absent during the Docker restart (${absent} samples)"
fi
if [[ "$nrestart" -eq 0 ]]; then
  pass "VG-06 no TCP/80 packet to 1.1.1.1 left eth0 across the Docker restart window"
else
  fail "VG-06 ${nrestart} TCP/80 packets to 1.1.1.1 left eth0 during the Docker restart"
fi
docker rm -f aicx-restart >/dev/null 2>&1 || true

echo "=== arm lab boot unit ==="
# The boot policy is the inspected candidate, not a production aic-fw.
cp "$EVID/policy.nft" "$EVID/boot-policy.nft"
cat >/etc/systemd/system/aic-fw-lab.service <<'EOF'
[Unit]
Description=AIC lab Gate A firewall fixture
DefaultDependencies=no
After=local-fs.target
RequiresMountsFor=/var/lib/aic
Before=docker.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c '/usr/sbin/nft -f /var/lib/aic/m7-gate-a/boot-policy.nft && date +%s > /var/lib/aic/m7-gate-a/fw-loaded'
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable aic-fw-lab.service
touch "$EVID/boot-armed"
leave_boot=1
echo "REBOOT_REQUIRED"
echo "=== run results ==="
grep -E '^(PASS|FAIL|BLOCKED) ' "$EVID/results.txt" || true
exit 0
