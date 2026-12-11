#!/usr/bin/env bash
# Gate A checks the main run did not finish, or did not attribute.
# Cross-project and control-network drops, a duplicate subnet, Docker
# restart continuity, and the lab boot unit. No LAN-overlapping network:
# that create is already evidenced and its removal stalls dockerd.
# Guest only. Does not flush Docker's iptables tables.
set -uo pipefail

if [[ "$(hostname)" != "aic-lab" ]]; then
  echo "FAIL setup: refusing to touch firewalls on $(hostname)" >&2
  exit 1
fi
if [[ "$(id -u)" -ne 0 ]]; then
  echo "FAIL setup: run as root inside the lab guest" >&2
  exit 1
fi

EVID=/var/lib/aic/m7-gate-a
mkdir -p "$EVID"
LOG="$EVID/tail.log"
: >"$LOG"
exec > >(tee -a "$LOG") 2>&1
: >"$EVID/tail-results.txt"

leave_boot=0
tcpdump_pid=""
presence_pid=""

note() { echo "NOTE $*"; }
pass() { echo "PASS $*"; echo "PASS $*" >> "$EVID/tail-results.txt"; }
fail() { echo "FAIL $*"; echo "FAIL $*" >> "$EVID/tail-results.txt"; }
blocked() { echo "BLOCKED $*"; echo "BLOCKED $*" >> "$EVID/tail-results.txt"; }

cleanup() {
  if [[ -n "$tcpdump_pid" ]]; then
    kill -INT "$tcpdump_pid" 2>/dev/null || true
    wait "$tcpdump_pid" 2>/dev/null || true
  fi
  if [[ -n "$presence_pid" ]]; then
    kill "$presence_pid" 2>/dev/null || true
    wait "$presence_pid" 2>/dev/null || true
  fi
  docker ps -aq --filter label=aic.experiment=m7-gate-a | xargs -r docker rm -f >/dev/null 2>&1 || true
  local nets
  nets="$(docker network ls -q --filter label=aic.experiment=m7-gate-a || true)"
  if [[ -n "$nets" ]]; then
    timeout -k 5 20 docker network rm $nets >/dev/null 2>&1 || true
  fi
  if [[ "$leave_boot" -eq 0 ]]; then
    systemctl disable --now aic-fw-lab.service >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/aic-fw-lab.service
    systemctl daemon-reload >/dev/null 2>&1 || true
    nft delete table inet aic_filter >/dev/null 2>&1 || true
    rm -f "$EVID/boot-armed"
  fi
}
trap cleanup EXIT

count_comment() {
  nft list table inet aic_filter 2>/dev/null \
    | grep "comment \"$1\"" \
    | sed -n 's/.*packets \([0-9][0-9]*\).*/\1/p' \
    | head -1
}

echo "=== M7 gate A tail $(date -u +%Y-%m-%dT%H:%M:%SZ) ==="
echo "kernel=$(uname -r) docker=$(docker version -f '{{.Server.Version}}' 2>/dev/null || echo missing)"

create_net() {
  local name="$1" subnet="$2" gw="$3" br="$4"
  timeout -k 5 20 docker network create --subnet "$subnet" --gateway "$gw" \
    --opt com.docker.network.bridge.name="$br" \
    --label aic.experiment=m7-gate-a "$name"
}

create_net aicx-pol 10.200.0.64/26 10.200.0.65 aicxpol || { fail "VG-01 could not create aicx-pol"; exit 1; }
create_net aicx-inet 10.200.0.128/26 10.200.0.129 aicxinet || { fail "VG-01 could not create aicx-inet"; exit 1; }
create_net aicx-oth 10.200.0.192/26 10.200.0.193 aicxoth || { fail "VG-01 could not create aicx-oth"; exit 1; }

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
    iifname "aicxpol" counter drop comment "in_pol"
    iifname "aicxoth" counter drop comment "in_oth"
    iifname "aicxinet" counter drop comment "in_inet"
  }
  chain output {
    type filter hook output priority filter - 10; policy accept;
    oifname "aicxinet" meta mark 0x414943 ct mark set 0x414943 counter accept comment "out_probe"
    oifname "aicxpol" counter drop comment "out_pol"
    oifname "aicxinet" counter drop comment "out_inet"
    oifname "aicxoth" counter drop comment "out_oth"
  }
  chain forward {
    type filter hook forward priority filter - 10; policy accept;
    iifname "aicxpol" oifname "aicxpol" counter accept comment "peer_pol"
    iifname "aicxinet" oifname "aicxinet" counter accept comment "peer_inet"
    iifname "aicxoth" oifname "aicxoth" counter accept comment "peer_oth"
    iifname "aicxpol" counter drop comment "off_pol"
    iifname "aicxoth" counter drop comment "off_oth"
    iifname "aicxinet" ip daddr @protected counter drop comment "protected"
    iifname "aicxinet" ip saddr @auth_v4 meta l4proto tcp tcp dport { 80, 443 } counter accept comment "web"
    iifname "aicxinet" counter drop comment "off_inet"
    oifname "aicxinet" ip daddr @auth_v4 ct state established,related counter accept comment "return_ok"
    oifname "aicxpol" counter drop comment "ingress_pol"
    oifname "aicxinet" counter drop comment "ingress_inet"
    oifname "aicxoth" counter drop comment "ingress_oth"
  }
}
EOF
nft delete table inet aic_filter >/dev/null 2>&1 || true
nft -f "$EVID/policy.nft" || { fail "VG-02 tail policy rejected"; exit 1; }
pass "VG-02 tail policy installed"

dump_counters() {
  local tag="$1"
  echo "--- counters ${tag} ---"
  nft list table inet aic_filter | grep -E 'comment "' || true
}

docker run -d --pull never --name aicx-peer --network aicx-pol \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sh -c 'while true; do echo ready | nc -l -p 8080; done' >/dev/null
peer_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-pol").IPAddress}}' aicx-peer)"
note "peer=${peer_ip} oth gateway is 10.200.0.193 and is a host address"

before="$(count_comment off_oth)"
cross_out="$(timeout -k 3 12 docker run --rm --pull never --name aicx-cross --network aicx-oth \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine nc -w 2 "$peer_ip" 8080 2>&1 || true)"
after="$(count_comment off_oth)"
note "cross output=${cross_out} off_oth ${before:-0} -> ${after:-missing}"
dump_counters cross
if [[ -n "$before" && -n "$after" && $((after - before)) -gt 0 ]]; then
  pass "VG-01 cross-project TCP incremented off_oth"
else
  fail "VG-01 cross-project TCP did not increment off_oth (${before:-missing} -> ${after:-missing})"
fi

docker run -d --pull never --name aicx-auth --network aicx-inet \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sleep 90 >/dev/null
docker run -d --pull never --name aicx-ctl --network aic-control \
  --label aic.experiment=m7-gate-a \
  --cap-drop ALL --memory 32m --pids-limit 32 \
  alpine sleep 90 >/dev/null
ctl_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "aic-control").IPAddress}}' aicx-ctl)"
note "control listener ${ctl_ip}"
ip route get "$ctl_ip" || true

before_p="$(count_comment protected)"
before_in="$(count_comment in_inet)"
ctl_out="$(timeout -k 3 8 docker exec aicx-auth nc -w 2 "$ctl_ip" 8080 2>&1 || true)"
after_p="$(count_comment protected)"
after_in="$(count_comment in_inet)"
note "control nc=${ctl_out} protected ${before_p:-0}->${after_p:-missing} in_inet ${before_in:-0}->${after_in:-missing}"
if [[ -n "$before_p" && -n "$after_p" && $((after_p - before_p)) -gt 0 ]]; then
  pass "VG-02 forward to the control network incremented protected"
elif [[ -n "$before_in" && -n "$after_in" && $((after_in - before_in)) -gt 0 ]]; then
  pass "VG-02 control-network attempt was dropped on input, not left open"
else
  fail "VG-02 control-network attempt matched neither protected nor in_inet"
fi

before_p="$(count_comment protected)"
before_in="$(count_comment in_inet)"
gw_out="$(timeout -k 3 8 docker exec aicx-auth nc -w 2 10.200.0.193 8080 2>&1 || true)"
after_p="$(count_comment protected)"
after_in="$(count_comment in_inet)"
note "other-gateway 10.200.0.193 nc=${gw_out} protected ${before_p:-0}->${after_p:-missing} in_inet ${before_in:-0}->${after_in:-missing}"
if [[ -n "$before_in" && -n "$after_in" && $((after_in - before_in)) -gt 0 ]]; then
  pass "VG-02 the other bridge gateway is a host address and was dropped on input"
else
  fail "VG-02 other bridge gateway was not dropped on input"
fi

before_p="$(count_comment protected)"
far_out="$(timeout -k 3 8 docker exec aicx-auth nc -w 2 10.200.0.200 8080 2>&1 || true)"
after_p="$(count_comment protected)"
note "other-subnet 10.200.0.200 nc=${far_out} protected ${before_p:-0}->${after_p:-missing}"
if [[ -n "$before_p" && -n "$after_p" && $((after_p - before_p)) -gt 0 ]]; then
  pass "VG-02 forward to an unassigned address in another experiment subnet incremented protected"
else
  fail "VG-02 forward to 10.200.0.200 did not increment protected"
fi

echo "=== duplicate subnet ==="
dup_out="$(timeout -k 5 15 docker network create --subnet 10.200.0.64/26 --gateway 10.200.0.65 \
  --label aic.experiment=m7-gate-a aicx-dup 2>&1 || true)"
note "duplicate subnet create: ${dup_out}"
if timeout -k 5 10 docker network inspect aicx-dup >/dev/null 2>&1; then
  fail "VG-01 Docker created a second network on 10.200.0.64/26"
  timeout -k 5 15 docker network rm aicx-dup >/dev/null 2>&1 || note "duplicate removal did not finish"
else
  pass "VG-01 Docker rejected a second subnet on 10.200.0.64/26"
fi

echo "=== docker restart ==="
docker rm -f aicx-restart >/dev/null 2>&1 || true
docker run -d --pull never --name aicx-restart --restart always --network aicx-inet \
  --label aic.experiment=m7-gate-a \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sh -c 'while true; do nc -w 1 1.1.1.1 80 || true; sleep 0.2; done' >/dev/null \
  || { fail "VG-06 restart container did not start"; exit 1; }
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
: >"$EVID/restart.pcap"
tcpdump -ni eth0 -w "$EVID/restart.pcap" 'host 1.1.1.1 and tcp port 80' >/dev/null 2>&1 &
tcpdump_pid=$!
sleep 0.4
restart_rc=0
timeout -k 10 60 systemctl restart docker || restart_rc=$?
sleep 1
kill -INT "$tcpdump_pid" 2>/dev/null || true
wait "$tcpdump_pid" 2>/dev/null || true
tcpdump_pid=""
kill "$presence_pid" 2>/dev/null || true
wait "$presence_pid" 2>/dev/null || true
presence_pid=""
sleep 0.4
absent="$(grep -c ABSENT "$EVID/restart-presence.log" || true)"
restart_bytes="$(stat -c %s "$EVID/restart.pcap" 2>/dev/null || echo 0)"
restart_pkts="$(tcpdump -nnr "$EVID/restart.pcap" 2>/dev/null | grep -cE '(^| )IP6? ' || true)"
note "docker restart rc=${restart_rc} absent_samples=${absent} eth0_packets=${restart_pkts} bytes=${restart_bytes}"
if [[ "$restart_rc" -ne 0 ]]; then
  fail "VG-06 systemctl restart docker did not finish (rc=${restart_rc})"
elif nft list table inet aic_filter >/dev/null 2>&1 && [[ "$absent" -eq 0 ]]; then
  pass "VG-06 inet aic_filter stayed present across the Docker restart"
else
  fail "VG-06 inet aic_filter was absent during the Docker restart (${absent} samples)"
fi
if [[ "$restart_rc" -eq 0 && "$restart_pkts" -eq 0 && "$restart_bytes" -le 24 ]]; then
  pass "VG-06 no TCP/80 packet to 1.1.1.1 left eth0 across the Docker restart window"
elif [[ "$restart_rc" -eq 0 ]]; then
  fail "VG-06 ${restart_pkts} TCP/80 packets (${restart_bytes} bytes) to 1.1.1.1 left eth0 during the Docker restart"
fi
if docker network inspect aic-control >/dev/null 2>&1; then
  pass "VG-06 Docker restart left aic-control in place"
else
  fail "VG-06 Docker restart disturbed aic-control"
fi

echo "=== arm lab boot unit ==="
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
if systemctl enable aic-fw-lab.service; then
  date -u +%Y-%m-%dT%H:%M:%SZ >"$EVID/boot-armed"
  leave_boot=1
  note "lab boot unit enabled; reboot is still required before VG-06 boot can pass"
  pass "VG-06 lab boot unit is installed and not yet rebooted"
else
  fail "VG-06 could not enable the lab boot unit"
fi

echo "=== tail results ==="
cat "$EVID/tail-results.txt"
if [[ "$leave_boot" -eq 1 ]]; then
  echo "REBOOT_REQUIRED"
fi
