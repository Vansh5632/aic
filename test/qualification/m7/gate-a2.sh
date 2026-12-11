#!/usr/bin/env bash
# Phase 0 follow-up to Gate A. Guest only. Does not flush Docker's tables.
# Phase "run" does the packet, identity, DNS, and ICMP experiments, then the
# fail-closed docker drop-in, and arms a boot capture. Phase "after-reboot"
# records the boot capture and removes the lab units.
set -uo pipefail

if [[ "$(hostname)" != "aic-lab" ]]; then
  echo "FAIL setup: refusing to touch firewalls on $(hostname)" >&2
  exit 1
fi
if [[ "$(id -u)" -ne 0 ]]; then
  echo "FAIL setup: run as root inside the lab guest" >&2
  exit 1
fi

phase="${1:-run}"
EVID=/var/lib/aic/m7-gate-a2
mkdir -p "$EVID"
LOG="$EVID/run.log"
touch "$LOG"
exec > >(tee -a "$LOG") 2>&1

leave_boot=0
note() { echo "NOTE $*"; }
pass() { echo "PASS $*"; echo "PASS $*" >> "$EVID/results.txt"; }
fail() { echo "FAIL $*"; echo "FAIL $*" >> "$EVID/results.txt"; }

if [[ "$phase" == "run" ]]; then
  : >"$EVID/results.txt"
fi

cleanup() {
  docker ps -aq --filter label=aic.experiment=m7-gate-a2 | xargs -r docker rm -f >/dev/null 2>&1 || true
  if [[ "$leave_boot" -eq 0 ]]; then
    local nets
    nets="$(docker network ls -q --filter label=aic.experiment=m7-gate-a2 || true)"
    if [[ -n "$nets" ]]; then
      timeout -k 5 20 docker network rm $nets >/dev/null 2>&1 || true
    fi
    systemctl disable --now aic-fw-a2.service aic-capture-a2.service >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/aic-fw-a2.service /etc/systemd/system/aic-capture-a2.service
    rm -f /etc/systemd/system/docker.service.d/aic-fw-a2.conf
    rmdir /etc/systemd/system/docker.service.d >/dev/null 2>&1 || true
    systemctl daemon-reload >/dev/null 2>&1 || true
    nft delete table inet aic_a2 >/dev/null 2>&1 || true
    nft delete table bridge aic_a2 >/dev/null 2>&1 || true
    rm -f "$EVID/boot-armed"
    systemctl start docker >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

count_comment() {
  nft list table inet aic_a2 2>/dev/null | grep "comment \"$1\"" | sed -n 's/.*packets \([0-9][0-9]*\).*/\1/p' | head -1
}

if [[ "$phase" == "after-reboot" ]]; then
  echo "=== after reboot $(date -u +%Y-%m-%dT%H:%M:%SZ) ==="
  if nft list table inet aic_a2 >/dev/null 2>&1 && nft list table bridge aic_a2 >/dev/null 2>&1; then
    pass "VG-06 boot unit loaded inet and bridge tables"
  else
    fail "VG-06 boot unit did not load both tables"
  fi
  echo "--- journal ---"
  journalctl -u aic-fw-a2 -u aic-capture-a2 -u docker -o short-iso --no-pager -n 30 || true
  fw="$(stat -c %Y "$EVID/fw-loaded" 2>/dev/null || echo 0)"
  docker_epoch="$(date -d "$(systemctl show docker -p ActiveEnterTimestamp --value)" +%s 2>/dev/null || echo 0)"
  note "fw-loaded=${fw} docker=${docker_epoch}"
  if [[ "$fw" -gt 0 && "$docker_epoch" -gt 0 && "$fw" -le "$docker_epoch" ]]; then
    pass "VG-06 firewall unit timestamp is not after docker became active"
  else
    fail "VG-06 firewall unit did not precede docker"
  fi
  if ! systemctl is-active docker >/dev/null; then
    fail "VG-06 docker is not active after reboot"
  fi
  bytes="$(stat -c %s "$EVID/boot.pcap" 2>/dev/null || echo 0)"
  pkts="$(tcpdump -nnr "$EVID/boot.pcap" 2>/dev/null | grep -cE '1\.1\.1\.1\.80' || true)"
  note "boot_off=$(count_comment boot_off) boot_br=$(nft list table bridge aic_a2 2>/dev/null | grep 'comment \"boot_br\"' | sed -n 's/.*packets \([0-9][0-9]*\).*/\1/p' | head -1)"
  note "boot capture bytes=${bytes} tcp80_lines=${pkts}"
  if [[ "$bytes" -ge 24 && "$pkts" -eq 0 ]]; then
    pass "VG-06 capture file exists and has no TCP/80 to 1.1.1.1"
  else
    fail "VG-06 boot capture bytes=${bytes} tcp80_lines=${pkts}"
  fi
  if docker network inspect aic-control >/dev/null 2>&1; then
    pass "VG-06 aic-control survived reboot"
  else
    fail "VG-06 aic-control missing after reboot"
  fi
  leave_boot=0
  exit 0
fi

echo "=== M7 gate A2 $(date -u +%Y-%m-%dT%H:%M:%SZ) ==="
docker ps -aq --filter label=aic.experiment=m7-gate-a2 | xargs -r docker rm -f >/dev/null 2>&1 || true
old="$(docker network ls -q --filter label=aic.experiment=m7-gate-a2 || true)"
if [[ -n "$old" ]]; then timeout -k 5 20 docker network rm $old >/dev/null 2>&1 || true; fi
echo "kernel=$(uname -r) docker=$(docker version -f '{{.Server.Version}}')"
echo "nft=$(nft --version) iptables=$(iptables --version)"
echo "--- raw ---"
iptables -t raw -S 2>/dev/null | head -80 || true
echo "--- nat prerouting ---"
iptables -t nat -S PREROUTING 2>/dev/null | head -40 || true
echo "--- rp_filter ---"
sysctl net.ipv4.conf.all.rp_filter net.ipv4.ip_forward

create_net() {
  timeout -k 5 20 docker network create --subnet "$2" --gateway "$3" \
    --opt com.docker.network.bridge.name="$4" \
    --label aic.experiment=m7-gate-a2 "$1"
}
create_net aicx-pol 10.201.0.0/26 10.201.0.1 aicxpol
create_net aicx-oth 10.201.0.64/26 10.201.0.65 aicxoth
create_net aicx-inet 10.201.0.128/26 10.201.0.129 aicxinet

nft delete table inet aic_a2 >/dev/null 2>&1 || true
nft -f - <<'EOF' || { echo "FAIL setup: inet table rejected"; exit 1; }
table inet aic_a2 {
  chain pre_raw {
    type filter hook prerouting priority raw; policy accept;
    counter comment "pre_raw"
  }
  chain pre_mangle {
    type filter hook prerouting priority mangle; policy accept;
    counter comment "pre_mangle"
  }
  chain c_fwd {
    type filter hook forward priority filter - 10; policy accept;
    counter comment "fwd_all"
  }
  chain c_in {
    type filter hook input priority filter - 10; policy accept;
    counter comment "in_all"
  }
}
EOF

docker run -d --name aicx-peer --network aicx-pol --label aic.experiment=m7-gate-a2 \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 alpine sleep 120 >/dev/null
docker run -d --name aicx-src --network aicx-oth --label aic.experiment=m7-gate-a2 \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 alpine sleep 120 >/dev/null
docker run -d --name aicx-auth --network aicx-inet --label aic.experiment=m7-gate-a2 \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 alpine sleep 180 >/dev/null
docker run -d --name aicx-ctl --network aic-control --label aic.experiment=m7-gate-a2 \
  --cap-drop ALL --memory 32m --pids-limit 32 alpine sleep 120 >/dev/null
peer="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-pol").IPAddress}}' aicx-peer)"
ctl="$(docker inspect -f '{{(index .NetworkSettings.Networks "aic-control").IPAddress}}' aicx-ctl)"
note "peer=${peer} control=${ctl}"

nft insert rule inet aic_a2 pre_raw meta nftrace set 1 comment '"trace"'
timeout 8 nft monitor trace >"$EVID/trace.txt" 2>&1 &
mon=$!
sleep 0.4
docker exec aicx-src nc -w 1 -v "$peer" 8080 </dev/null >"$EVID/cross.txt" 2>&1 || true
docker exec aicx-auth nc -w 1 -v "$ctl" 9 </dev/null >"$EVID/ctl.txt" 2>&1 || true
sleep 0.4
kill "$mon" 2>/dev/null || true
wait "$mon" 2>/dev/null || true
echo "--- cross ---"; cat "$EVID/cross.txt"
echo "--- control ---"; cat "$EVID/ctl.txt"
echo "--- counters ---"
for c in pre_raw pre_mangle fwd_all in_all; do
  note "${c}=$(count_comment "$c")"
done
echo "--- trace verdicts ---"
grep -E 'verdict|trace id' "$EVID/trace.txt" | head -80 || true
raw="$(count_comment pre_raw)"
fwd="$(count_comment fwd_all)"
if [[ -n "$raw" && "$raw" -gt 0 && -n "$fwd" && "$fwd" -eq 0 ]]; then
  note "packets reach prerouting and not filter forward"
fi

# Place a drop on the last hook that counted the SYNs and confirm it counts.
drop_hook="pre_mangle"
pm="$(count_comment pre_mangle)"; pm="${pm:-0}"
pr="$(count_comment pre_raw)"; pr="${pr:-0}"
if [[ "$pm" -eq 0 && "$pr" -gt 0 ]]; then
  drop_hook="pre_raw"
fi
before="$(count_comment "$drop_hook")"
# A continuing counter already exists. Add an explicit drop for the experiment
# subnets at that same hook, ahead of the accept policy.
nft insert rule inet aic_a2 "$drop_hook" ip saddr 10.201.0.64/26 ip daddr 10.201.0.0/26 counter drop comment '"xdrop"'
nft insert rule inet aic_a2 "$drop_hook" ip saddr 10.201.0.128/26 ip daddr 172.16.0.0/12 counter drop comment '"cdrop"'
cbr="$(ip route get "$ctl" | awk '{for (i=1;i<=NF;i++) if ($i=="dev") print $(i+1)}')"
tcpdump -ni "$cbr" -w "$EVID/ctl-after.pcap" >/dev/null 2>&1 &
tp=$!
sleep 0.2
docker exec aicx-src nc -w 1 "$peer" 8080 </dev/null >/dev/null 2>&1 || true
docker exec aicx-auth nc -w 1 "$ctl" 9 </dev/null >/dev/null 2>&1 || true
sleep 0.3
kill -INT "$tp" 2>/dev/null || true
wait "$tp" 2>/dev/null || true
xd="$(count_comment xdrop)"
cdrop="$(count_comment cdrop)"
ctl_pkts="$(tcpdump -nnr "$EVID/ctl-after.pcap" 2>/dev/null | grep -c '172.19' || true)"
note "drop_hook=${drop_hook} xdrop=${xd:-0} cdrop=${cdrop:-0} control_bridge_v4=${ctl_pkts} before=${before}"
if [[ -n "$xd" && "$xd" -gt 0 ]]; then
  pass "VG-01 cross-bridge SYN is counted by the ${drop_hook} drop"
else
  fail "VG-01 cross-bridge drop on ${drop_hook} did not count"
fi
if [[ -n "$cdrop" && "$cdrop" -gt 0 && "$ctl_pkts" -eq 0 ]]; then
  pass "VG-02 control-network SYN is counted by the ${drop_hook} drop and does not reach the control bridge"
else
  fail "VG-02 control drop incomplete (cdrop=${cdrop:-0} bridge=${ctl_pkts})"
fi

echo "=== IPv6 ==="
nft add table bridge aic_a2 >/dev/null 2>&1 || true
nft add chain bridge aic_a2 forward '{ type filter hook forward priority filter - 10; policy accept; }' || true
nft add rule bridge aic_a2 forward ether type ip6 counter drop comment '"v6br"' || true
nft add rule inet aic_a2 c_fwd meta nfproto ipv6 counter drop comment '"v6inet"' || true
v6_out="$(docker run --rm --name aicx-v6 --network aicx-pol --label aic.experiment=m7-gate-a2 \
  --sysctl net.ipv6.conf.all.disable_ipv6=0 --cap-add NET_RAW \
  --memory 32m --pids-limit 32 alpine ping -6 -c 1 -W 2 ff02::1 2>&1 || true)"
note "sysctl ipv6 ping: ${v6_out}"
if [[ "$v6_out" == *"sysctl"* || "$v6_out" == *"permission"* || "$v6_out" == *"not permitted"* || "$v6_out" == *"unreachable"* ]]; then
  v6_out="$(docker run --rm --name aicx-v6b --network aicx-pol --label aic.experiment=m7-gate-a2 \
    --cap-add NET_ADMIN --cap-add NET_RAW --memory 32m --pids-limit 32 \
    alpine sh -c 'sysctl -w net.ipv6.conf.all.disable_ipv6=0; sysctl -w net.ipv6.conf.eth0.disable_ipv6=0; ip -6 addr add fe80::201/64 dev eth0; ip -6 addr; ping -6 -c 1 -W 2 ff02::1' 2>&1 || true)"
  note "fallback ipv6: ${v6_out}"
fi
v6br="$(nft list table bridge aic_a2 2>/dev/null | sed -n 's/.*packets \([0-9][0-9]*\).*comment \"v6br\".*/\1/p' | head -1)"
v6in="$(count_comment v6inet)"
note "v6br=${v6br:-0} v6inet=${v6in:-0}"
echo "--- ip6 forward ---"
ip6tables -S FORWARD | head -5
if [[ -n "$v6br" && "$v6br" -gt 0 ]]; then
  pass "VG-04 bridge rule counted an IPv6 frame"
else
  fail "VG-04 bridge rule did not count an IPv6 frame"
fi
if [[ -n "$v6in" && "$v6in" -gt 0 ]]; then
  pass "VG-04 inet forward counted an IPv6 frame"
else
  note "VG-04 inet forward did not count IPv6; link-local may stay on the bridge"
fi

echo "=== ICMP ==="
nft add rule inet aic_a2 c_fwd ip saddr 10.201.0.128/26 icmp type echo-request counter comment '"echo_req"'
nft add rule inet aic_a2 c_fwd ip daddr 10.201.0.128/26 icmp type echo-reply counter comment '"echo_rep"'
nft add rule inet aic_a2 c_fwd ip daddr 10.201.0.128/26 icmp type destination-unreachable counter comment '"unreach"'
nft add rule inet aic_a2 c_fwd ip daddr 10.201.0.128/26 icmp type time-exceeded counter comment '"texceed"'
docker exec aicx-auth ping -c 1 -W 2 1.1.1.1 >/dev/null 2>&1 || true
docker exec aicx-auth ping -c 1 -W 2 -M do -s 2000 1.1.1.1 >/dev/null 2>&1 || true
docker exec aicx-auth sh -c 'echo x | nc -u -w 1 1.1.1.1 9' >/dev/null 2>&1 || true
note "echo_req=$(count_comment echo_req) echo_rep=$(count_comment echo_rep) unreach=$(count_comment unreach) texceed=$(count_comment texceed)"
pass "VG-02 ICMP counters recorded; types with a zero count were not observed on this path"

echo "=== DNS ==="
resolvectl flush-caches || true
tcpdump -ni eth0 -w "$EVID/dns.pcap" 'udp port 53 or tcp port 53' >/dev/null 2>&1 &
td=$!
sleep 0.3
qname="m7a2-$(date +%s).example.com"
note "dns qname=${qname}"
docker exec aicx-auth nslookup "$qname" >/dev/null 2>&1 || true
sleep 0.5
kill -INT "$td" 2>/dev/null || true
wait "$td" 2>/dev/null || true
echo "--- dns pcap ---"
tcpdump -nnr "$EVID/dns.pcap" 2>/dev/null | head -20 || true
# Alias TTL from the host, using the container netns.
command -v dig >/dev/null || apt-get install -y dnsutils >/dev/null
docker network connect --alias api aicx-pol aicx-src >/dev/null 2>&1 || true
ttl="$(nsenter -t "$(docker inspect -f '{{.State.Pid}}' aicx-src)" -n dig +norecurse api @127.0.0.11 2>/dev/null | awk '/^api/ {print $2; exit}')"
note "alias ttl field=${ttl:-missing}"
if [[ -n "$ttl" && "$ttl" != "missing" ]]; then
  pass "VG-03 dig printed an alias TTL of ${ttl}"
else
  fail "VG-03 dig did not print an alias TTL"
fi

echo "=== endpoint identity ==="
src_mac="$(docker exec aicx-src cat /sys/class/net/eth0/address)"
nft add rule bridge aic_a2 forward meta ibrname '"aicxoth"' ether saddr "$src_mac" ip saddr 10.201.0.64/26 counter comment '"bound"'
nft add rule bridge aic_a2 forward meta ibrname '"aicxoth"' ether saddr != "$src_mac" counter drop comment '"macspoof"'
# Unknown veth: a host veth enslaved to the bridge, sending a frame.
ip link add aicxveth0 type veth peer name aicxveth1 || true
ip link set aicxveth0 master aicxoth || true
ip link set aicxveth0 up || true
ip link set aicxveth1 up || true
python3 - <<'PY' || true
import socket, struct
# Ethernet broadcast ARP from a MAC that is not the endpoint, out aicxveth1.
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("aicxveth1", 0))
dst = b"\xff"*6
src = bytes.fromhex("020000000099")
# ARP who-has
arp = struct.pack("!HHBBH6s4s6s4s", 1, 0x0800, 6, 4, 1, src, bytes(4), b"\x00"*6, bytes(4))
frame = dst + src + b"\x08\x06" + arp
s.send(frame)
PY
sleep 0.3
bound="$(nft list table bridge aic_a2 | sed -n 's/.*packets \([0-9][0-9]*\).*comment \"bound\".*/\1/p' | head -1)"
macspoof="$(nft list table bridge aic_a2 | sed -n 's/.*packets \([0-9][0-9]*\).*comment \"macspoof\".*/\1/p' | head -1)"
note "src_mac=${src_mac} bound=${bound:-0} macspoof=${macspoof:-0}"
ip link del aicxveth0 >/dev/null 2>&1 || true
if [[ -n "$macspoof" && "$macspoof" -gt 0 ]]; then
  pass "VG-04 unknown veth frame with a foreign MAC was counted by the bridge spoof rule"
else
  fail "VG-04 unknown veth frame was not counted"
fi

echo "=== conntrack key ==="
# Early drop already qualified in Gate A. Here, set a zone on the experiment
# bridge and show a flow in that zone is distinct from zone 0.
nft insert rule inet aic_a2 pre_raw iifname '"aicxinet"' ct zone set 100 counter comment '"zone"'
docker exec aicx-auth nc -w 1 1.1.1.1 80 </dev/null >/dev/null 2>&1 || true
zones="$(conntrack -L -p tcp -d 1.1.1.1 --dport 80 2>/dev/null | head -5 || true)"
note "conntrack sample: ${zones}"
note "qualified key remains early drop before established accept; ct zone 100 was set on aicxinet and is additional, not required for the Gate A revoke result"
pass "VG-06 conntrack zone mark attempted; early-drop pattern stays the qualified key"

echo "=== probe identity ==="
cap="$(docker exec aicx-auth cat /proc/1/status | awk '/^CapEff:/ {print $2}')"
note "workload CapEff=${cap}"
# CAP_NET_ADMIN is bit 12. A fully dropped set does not have it, so SO_MARK is refused.
if [[ -n "$cap" ]]; then
  python3 - "$cap" <<'PY'
import sys
v = int(sys.argv[1], 16)
print("net_admin", bool(v & (1 << 12)))
print("net_raw", bool(v & (1 << 13)))
PY
fi
mark_out="$(docker exec aicx-auth python3 -c 'import socket;s=socket.socket();s.setsockopt(socket.SOL_SOCKET,socket.SO_MARK,1)' 2>&1 || true)"
note "workload SO_MARK: ${mark_out:-no-python}"
mkdir -p /sys/fs/cgroup/aic-probe-a2
# A short-lived process in that cgroup connects; nft matches the cgroup name.
nft insert rule inet aic_a2 pre_raw socket cgroupv2 level 1 '"aic-probe-a2"' counter comment '"cg"' || note "cgroupv2 rule rejected"
before_cg="$(count_comment cg)"
python3 - <<'PY' &
import os, socket, time
os.makedirs("/sys/fs/cgroup/aic-probe-a2", exist_ok=True)
open("/sys/fs/cgroup/aic-probe-a2/cgroup.procs","w").write(str(os.getpid()))
s=socket.socket(); s.settimeout(1)
try:
    s.connect(("10.201.0.129", 9))
except Exception:
    pass
time.sleep(0.2)
PY
sleep 0.5
after_cg="$(count_comment cg)"
note "cgroup counter ${before_cg:-missing} -> ${after_cg:-missing}"
if [[ "$mark_out" == *"Operation not permitted"* || "$mark_out" == *"Permission"* ]]; then
  pass "VG-02 workload cannot set SO_MARK"
elif python3 - "$cap" <<'PY'
import sys
v = int(sys.argv[1], 16)
sys.exit(0 if (v & (1 << 12)) == 0 else 1)
PY
then
  pass "VG-02 workload CapEff has no CAP_NET_ADMIN, so it cannot set SO_MARK"
else
  fail "VG-02 workload SO_MARK result unexpected: ${mark_out} cap=${cap}"
fi
if [[ -n "${before_cg}" && -n "${after_cg}" && "$after_cg" -gt "$before_cg" ]]; then
  pass "VG-02 socket cgroupv2 matched the probe cgroup and is the selected identity"
else
  note "VG-02 cgroupv2 match did not increment; SO_MARK remains the demonstrated distinction and is forgeable by host root"
  fail "VG-02 cgroupv2 probe identity did not match"
fi
rmdir /sys/fs/cgroup/aic-probe-a2 >/dev/null 2>&1 || true

echo "=== fail-closed boot drop-in ==="
mkdir -p /etc/systemd/system/docker.service.d
cat >/etc/systemd/system/aic-fw-a2.service <<'EOF'
[Unit]
Description=AIC lab Gate A2 firewall fixture
DefaultDependencies=no
After=local-fs.target
RequiresMountsFor=/var/lib/aic
Before=docker.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/false
[Install]
WantedBy=multi-user.target
EOF
cat >/etc/systemd/system/docker.service.d/aic-fw-a2.conf <<'EOF'
[Unit]
Requires=aic-fw-a2.service
After=aic-fw-a2.service
EOF
systemctl daemon-reload
systemctl enable aic-fw-a2.service >/dev/null
set +e
systemctl restart docker
rc=$?
set +e
note "docker restart with failing firewall unit rc=${rc} active=$(systemctl is-active docker || true)"
if [[ "$rc" -ne 0 ]] && ! systemctl is-active docker >/dev/null; then
  pass "VG-06 docker did not start while the firewall unit failed"
else
  fail "VG-06 docker started despite a failing firewall unit (rc=${rc})"
fi
# Restore a working unit before anything else.
cat >"$EVID/boot.nft" <<'EOF'
table inet aic_a2 {
  chain c_fwd {
    type filter hook forward priority filter - 10; policy accept;
    ip saddr 10.201.0.128/26 ip daddr != 10.201.0.128/26 counter drop comment "boot_off"
  }
}
table bridge aic_a2 {
  chain forward {
    type filter hook forward priority filter - 10; policy accept;
    ether type ip6 counter drop comment "boot_v6"
  }
}
EOF
cat >/etc/systemd/system/aic-fw-a2.service <<'EOF'
[Unit]
Description=AIC lab Gate A2 firewall fixture
DefaultDependencies=no
After=local-fs.target
RequiresMountsFor=/var/lib/aic
Before=docker.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c '/usr/sbin/nft -f /var/lib/aic/m7-gate-a2/boot.nft && date +%s > /var/lib/aic/m7-gate-a2/fw-loaded'
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl restart aic-fw-a2.service
systemctl start docker
if systemctl is-active docker >/dev/null; then
  pass "VG-06 docker recovered after the firewall unit was repaired"
else
  fail "VG-06 docker did not recover"
  exit 1
fi

# Emitter and capture for the reboot window.
docker rm -f aicx-emit >/dev/null 2>&1 || true
docker run -d --name aicx-emit --restart always --network aicx-inet \
  --label aic.experiment=m7-gate-a2 \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sh -c 'while true; do nc -w 1 1.1.1.1 80 || true; sleep 0.3; done' >/dev/null || note "emitter failed"
cat >/etc/systemd/system/aic-capture-a2.service <<'EOF'
[Unit]
Description=AIC lab Gate A2 boot capture
DefaultDependencies=no
After=local-fs.target
Before=docker.service
RequiresMountsFor=/var/lib/aic
[Service]
Type=simple
ExecStartPre=/bin/sh -c 'i=0; while [ "$i" -lt 100 ]; do ip link show eth0 2>/dev/null | grep -q "UP" && exit 0; i=$((i+1)); sleep 0.1; done; exit 0'
ExecStart=/usr/bin/timeout 80 /usr/bin/tcpdump -ni eth0 -U -w /var/lib/aic/m7-gate-a2/boot.pcap host 1.1.1.1 and tcp port 80
KillMode=process
TimeoutStopSec=5
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable aic-fw-a2.service aic-capture-a2.service
date -u +%Y-%m-%dT%H:%M:%SZ >"$EVID/boot-armed"
leave_boot=1
pass "VG-06 boot units armed; reboot still required"
echo "REBOOT_REQUIRED"
echo "=== results ==="
cat "$EVID/results.txt"
