#!/usr/bin/env bash
# VG-01, VG-04, and VG-06 checks that earlier suites left open. Lab VM only.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
route_dev=aiclate
pre_route_dev=aicpre
foreign_net=aicm9bforeign

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
note() { echo "NOTE $*"; }
check() {
  local name="$1"
  shift
  if "$@"; then pass "$name"; else fail "$name"; fi
}
until_true() {
  local n=$(($1 * 2))
  shift
  while ((n-- > 0)); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}
is_uint() { [[ "${1:-}" =~ ^[0-9]+$ ]]; }
packets() {
  local listing
  listing="$(nft list ruleset)" || return 1
  printf '%s\n' "$listing" | python3 -c '
import sys
comment = sys.argv[1]
total = 0
found = False
for line in sys.stdin:
    if ("comment \"" + comment + "\"") not in line or "packets" not in line:
        continue
    found = True
    parts = line.split()
    total += int(parts[parts.index("packets") + 1])
if not found:
    raise SystemExit(1)
print(total)
' "$1"
}
job_state() { cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}'; }
job_done() {
  local state
  state="$(job_state "$1")"
  [[ "$state" == SUCCEEDED || "$state" == FAILED || "$state" == CANCELED || "$state" == TIMED_OUT || "$state" == LOST ]]
}

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
for row in sqlite3.connect(sys.argv[1], timeout=5).execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))' "$db" "$1"
}

stop_daemon() {
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  pid=""
}
trap 'stop_daemon; [[ -n "${forbid_pid:-}" ]] && kill "$forbid_pid" 2>/dev/null; [[ -n "${peer_pid:-}" ]] && kill "$peer_pid" 2>/dev/null; ip link delete "$route_dev" >/dev/null 2>&1 || true; ip link delete "$pre_route_dev" >/dev/null 2>&1 || true; timeout -k 5 15 docker network rm "$foreign_net" >/dev/null 2>&1 || true; ip netns del aicreuse >/dev/null 2>&1 || true; lab_reset' EXIT

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true

"$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17463 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >"$base/aicd.log" 2>&1 &
pid="$!"
if ! until_true 20 test -S "$base/aic.sock"; then
  fail "VG-01 aicd did not listen"
  echo "network: $fails failed"
  exit 1
fi
pass "VG-01 aicd listened"

ws="$(cli workspace create nw --idempotency-key nw-ws | awk '{print $1}')"
proj="$(cli project create nw --workspace "$ws" --idempotency-key nw-proj | awk '{print $1}')"

# Concurrent creates.
cli network create --project "$proj" --name c1 --profile INTERNAL --idempotency-key nw-c1 >/tmp/aic-nw-c1.out 2>&1 &
p1="$!"
cli network create --project "$proj" --name c2 --profile INTERNAL --idempotency-key nw-c2 >/tmp/aic-nw-c2.out 2>&1 &
p2="$!"
c1_rc=0
c2_rc=0
wait "$p1" || c1_rc=$?
wait "$p2" || c2_rc=$?
id1="$(awk 'NR==1 {print $1}' /tmp/aic-nw-c1.out)"
id2="$(awk 'NR==1 {print $1}' /tmp/aic-nw-c2.out)"
inspect1="$(cli network inspect "$id1" 2>/dev/null || true)"
inspect2="$(cli network inspect "$id2" 2>/dev/null || true)"
subnet_ready() {
  [[ -n "$(sql "SELECT subnet FROM network_instances WHERE network_id = '$1' ORDER BY generation DESC LIMIT 1")" ]]
}
until_true 40 subnet_ready "$id1" || true
until_true 40 subnet_ready "$id2" || true
sub1="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$id1' ORDER BY generation DESC LIMIT 1")"
sub2="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$id2' ORDER BY generation DESC LIMIT 1")"
overlap="$(python3 -c '
import ipaddress,sys
a,b=sys.argv[1],sys.argv[2]
print("yes" if a and b and ipaddress.ip_network(a).overlaps(ipaddress.ip_network(b)) else "no")
' "$sub1" "$sub2")"
if [[ "$c1_rc" == 0 && "$c2_rc" == 0 && -n "$id1" && -n "$id2" && "$id1" != "$id2" \
  && "$inspect1" == *' READY '* && "$inspect2" == *' READY '* \
  && -n "$sub1" && -n "$sub2" && "$sub1" != "$sub2" && "$overlap" == no ]]; then
  pass "VG-01 concurrent creates kept distinct prefixes"
else
  fail "VG-01 concurrent creates subnets ${sub1:-missing} ${sub2:-missing} inspect ${inspect1:-missing} ${inspect2:-missing}"
fi

# Pre-allocation LAN/VPN overlap. Occupy the next pool prefixes with a real
# host route and a foreign Docker network, then require later allocations to
# stay disjoint. The lab pool and prefix are operator flags, not defaults.
occupied_subs="$(sql "SELECT subnet FROM network_instances WHERE subnet IS NOT NULL AND subnet != ''")"
# shellcheck disable=SC2086
picked="$(python3 -c '
import ipaddress, sys
pool = ipaddress.ip_network(sys.argv[1], strict=False)
prefix = int(sys.argv[2])
used = [ipaddress.ip_network(item, strict=False) for item in sys.argv[3:] if item]
picked = []
for cand in pool.subnets(new_prefix=prefix):
    if any(cand.overlaps(item) for item in used):
        continue
    picked.append(str(cand))
    if len(picked) == 2:
        break
if len(picked) != 2:
    raise SystemExit(1)
print(picked[0], picked[1])
' "${NETWORK_POOL:-}" "${NETWORK_PREFIX:-}" $occupied_subs)" || picked=""
foreign_route_sub="$(awk '{print $1}' <<<"$picked")"
foreign_docker_sub="$(awk '{print $2}' <<<"$picked")"
foreign_docker_gw="$(python3 -c 'import ipaddress,sys; print(next(ipaddress.ip_network(sys.argv[1]).hosts()))' "$foreign_docker_sub" 2>/dev/null || true)"
note "VG-01 pre-allocation pool=${NETWORK_POOL:-missing} prefix=${NETWORK_PREFIX:-missing} occupied=${occupied_subs:-none}"
if [[ -n "$foreign_route_sub" && -n "$foreign_docker_sub" && -n "$foreign_docker_gw" ]]; then
  ip link add "$pre_route_dev" type dummy >/dev/null 2>&1 || true
  ip link set "$pre_route_dev" up >/dev/null 2>&1 || true
  ip route add "$foreign_route_sub" dev "$pre_route_dev" >/tmp/aic-nw-pre-route.err 2>&1 || true
  timeout -k 5 15 docker network create --driver bridge --subnet "$foreign_docker_sub" --gateway "$foreign_docker_gw" "$foreign_net" >/tmp/aic-nw-pre-docker.err 2>&1 || true
fi
route_obs="$(ip route show dev "$pre_route_dev" 2>/dev/null || true)"
docker_obs="$(docker network inspect "$foreign_net" --format '{{range .IPAM.Config}}{{.Subnet}}{{end}}' 2>/dev/null || true)"
note "VG-01 foreign host route observed: ${route_obs:-missing}"
note "VG-01 foreign docker network observed: name=$foreign_net subnet=${docker_obs:-missing}"
if [[ -z "$foreign_route_sub" || -z "$foreign_docker_sub" ]] \
  || ! grep -Fq "$foreign_route_sub" <<<"$route_obs" \
  || [[ "$docker_obs" != "$foreign_docker_sub" ]]; then
  fail "VG-01 the foreign host route or foreign Docker network was not installed in the pool route=${route_obs:-missing} docker=${docker_obs:-missing}"
  cat /tmp/aic-nw-pre-route.err /tmp/aic-nw-pre-docker.err >&2 || true
else
  pre1_rc=0
  pre2_rc=0
  cli network create --project "$proj" --name pre1 --profile INTERNAL --idempotency-key nw-pre1 >/tmp/aic-nw-pre1.out 2>&1 || pre1_rc=$?
  cli network create --project "$proj" --name pre2 --profile INTERNAL --idempotency-key nw-pre2 >/tmp/aic-nw-pre2.out 2>&1 || pre2_rc=$?
  pre1="$(awk 'NR==1 {print $1}' /tmp/aic-nw-pre1.out)"
  pre2="$(awk 'NR==1 {print $1}' /tmp/aic-nw-pre2.out)"
  inspect_pre1="$(cli network inspect "$pre1" 2>/dev/null || true)"
  inspect_pre2="$(cli network inspect "$pre2" 2>/dev/null || true)"
  until_true 40 subnet_ready "$pre1" || true
  until_true 40 subnet_ready "$pre2" || true
  pre_sub1="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$pre1' ORDER BY generation DESC LIMIT 1")"
  pre_sub2="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$pre2' ORDER BY generation DESC LIMIT 1")"
  pre_docker1="$(docker network inspect "$(sql "SELECT docker_id FROM network_instances WHERE network_id = '$pre1' ORDER BY generation DESC LIMIT 1")" --format '{{range .IPAM.Config}}{{.Subnet}}{{end}}' 2>/dev/null || true)"
  pre_docker2="$(docker network inspect "$(sql "SELECT docker_id FROM network_instances WHERE network_id = '$pre2' ORDER BY generation DESC LIMIT 1")" --format '{{range .IPAM.Config}}{{.Subnet}}{{end}}' 2>/dev/null || true)"
  disjoint="$(python3 -c '
import ipaddress, sys
pool = ipaddress.ip_network(sys.argv[1], strict=False)
foreign = [ipaddress.ip_network(item, strict=False) for item in sys.argv[2:4]]
allocated = [ipaddress.ip_network(item, strict=False) for item in sys.argv[4:] if item]
if len(allocated) != 4:
    print("no")
    raise SystemExit(0)
ok = all(item.subnet_of(pool) for item in allocated)
ok = ok and not allocated[0].overlaps(allocated[1])
ok = ok and allocated[0] == allocated[2] and allocated[1] == allocated[3]
ok = ok and all(not item.overlaps(other) for item in allocated for other in foreign)
print("yes" if ok else "no")
' "${NETWORK_POOL:-}" "$foreign_route_sub" "$foreign_docker_sub" "$pre_sub1" "$pre_sub2" "$pre_docker1" "$pre_docker2")"
  note "VG-01 allocated observed: sql=${pre_sub1:-missing} ${pre_sub2:-missing} docker=${pre_docker1:-missing} ${pre_docker2:-missing} disjoint=$disjoint"
  if [[ "$pre1_rc" == 0 && "$pre2_rc" == 0 && -n "$pre1" && -n "$pre2" && "$pre1" != "$pre2" \
    && "$inspect_pre1" == *' READY '* && "$inspect_pre2" == *' READY '* \
    && "$disjoint" == yes ]]; then
    pass "VG-01 allocated networks stayed disjoint from a foreign host route and a foreign Docker network in the pool"
  else
    fail "VG-01 pre-allocation overlap route=${foreign_route_sub} docker=${foreign_docker_sub} allocated sql=${pre_sub1:-missing} ${pre_sub2:-missing} docker=${pre_docker1:-missing} ${pre_docker2:-missing} inspect ${inspect_pre1:-missing} ${inspect_pre2:-missing}"
    cat /tmp/aic-nw-pre1.out /tmp/aic-nw-pre2.out >&2 || true
  fi
fi
ip route del "$foreign_route_sub" dev "$pre_route_dev" >/dev/null 2>&1 || true
ip link delete "$pre_route_dev" >/dev/null 2>&1 || true
timeout -k 5 15 docker network rm "$foreign_net" >/dev/null 2>&1 || true

# Late overlapping host route.
net_id="$id1"
subnet="$sub1"
late_conflict() {
  local inspect state
  inspect="$(cli network inspect "$net_id" 2>/dev/null || true)"
  state="$(sql "SELECT state || ' ' || quarantined FROM network_resources WHERE id = '$net_id'")"
  [[ "$inspect" == *quarantined=true* || "$inspect" == *DEGRADED* || "$inspect" == *RECOVERY_REQUIRED* \
    || "$state" == DEGRADED\ * || "$state" == RECOVERY_REQUIRED\ * || "$state" == *' 1' ]]
}
if [[ -z "$net_id" || -z "$subnet" ]]; then
  fail "VG-01 late route left inspect missing state=missing"
# The bridge already owns a connected route. A second metric lets both coexist.
elif ip link add "$route_dev" type dummy && ip link set "$route_dev" up && ip route add "$subnet" dev "$route_dev" metric 100 \
  && ip route show dev "$route_dev" | grep -Fq "$subnet"; then
  late_id=""
  if cli env create late --project "$proj" --idempotency-key nw-late-env >/tmp/aic-nw-late-env.out 2>&1; then
    late_id="$(awk 'NR==1 {print $1}' /tmp/aic-nw-late-env.out)"
  fi
  if [[ -z "$late_id" ]] \
    || ! cli network bind --project "$proj" --env "$late_id" --network "$net_id" --role PRIVATE >/tmp/aic-nw-late-bind.out 2>&1 \
    || ! cli env config late --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key nw-late-cfg >/tmp/aic-nw-late-cfg.out 2>&1; then
    fail "VG-01 late route left inspect $(cli network inspect "$net_id" 2>/dev/null || echo missing) state=$(sql "SELECT state || ' ' || quarantined FROM network_resources WHERE id = '$net_id'")"
    cat /tmp/aic-nw-late-env.out /tmp/aic-nw-late-bind.out /tmp/aic-nw-late-cfg.out >&2 || true
  else
    start_rc=0
    cli env start late --project "$proj" --idempotency-key nw-late-start >/tmp/aic-nw-late.err 2>&1 || start_rc=$?
    until_true 20 late_conflict || true
    inspect="$(cli network inspect "$net_id" 2>/dev/null || true)"
    state="$(sql "SELECT state || ' ' || quarantined FROM network_resources WHERE id = '$net_id'")"
    late_obs="$(cli env get "$late_id" 2>/dev/null | awk 'NR==1 {print $4}')"
    if late_conflict && [[ -n "$late_obs" && "$late_obs" != RUNNING ]]; then
      pass "VG-01 a late overlapping host route was not treated as still safe"
    else
      fail "VG-01 late route left inspect ${inspect:-missing} state=${state:-missing} start=${start_rc} observed=${late_obs:-missing}"
    fi
  fi
  ip route del "$subnet" dev "$route_dev" metric 100 >/dev/null 2>&1 || true
  ip link delete "$route_dev" >/dev/null 2>&1 || true
else
  fail "VG-01 the overlapping host route was not added"
fi

# Two connected environments for packet checks.
if ! cli network create --project "$proj" --name lan --profile INTERNAL --idempotency-key nw-lan >/tmp/aic-nw-lan.out 2>&1; then
  fail "VG-04 the connected environments did not authorize"
  cat /tmp/aic-nw-lan.out >&2 || true
  echo "network: $fails failed"
  exit 1
fi
net="$(awk 'NR==1 {print $1}' /tmp/aic-nw-lan.out)"
if ! cli env create weba --project "$proj" --idempotency-key nw-a >/tmp/aic-nw-a.out 2>&1 \
  || ! cli env create webb --project "$proj" --idempotency-key nw-b >/tmp/aic-nw-b.out 2>&1; then
  fail "VG-04 the connected environments did not authorize"
  cat /tmp/aic-nw-a.out /tmp/aic-nw-b.out >&2 || true
  echo "network: $fails failed"
  exit 1
fi
env_a="$(awk 'NR==1 {print $1}' /tmp/aic-nw-a.out)"
env_b="$(awk 'NR==1 {print $1}' /tmp/aic-nw-b.out)"
if [[ -z "$net" || -z "$env_a" || -z "$env_b" ]] \
  || ! cli network bind --project "$proj" --env "$env_a" --network "$net" --role SHARED >/dev/null \
  || ! cli network bind --project "$proj" --env "$env_b" --network "$net" --role SHARED >/dev/null \
  || ! cli env config weba --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key nw-a-cfg >/dev/null \
  || ! cli env config webb --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key nw-b-cfg >/dev/null \
  || ! cli env start weba --project "$proj" --idempotency-key nw-a-start >/dev/null \
  || ! cli env start webb --project "$proj" --idempotency-key nw-b-start >/dev/null; then
  fail "VG-04 the connected environments did not authorize"
  tail -n 40 "$base/aicd.log" >&2 || true
  echo "network: $fails failed"
  exit 1
fi
ready_ab() {
  [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_a' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]] \
    && [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_b' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]]
}
if ! until_true 90 ready_ab; then
  fail "VG-04 the connected environments did not authorize"
  tail -n 40 "$base/aicd.log" >&2 || true
  echo "network: $fails failed"
  exit 1
fi

wid_a="$(docker ps -q --filter "label=aic.environment_id=$env_a" --filter "label=aic.role=workload" | head -n 1)"
wid_b="$(docker ps -q --filter "label=aic.environment_id=$env_b" --filter "label=aic.role=workload" | head -n 1)"
pid_a="$(docker inspect -f '{{.State.Pid}}' "$wid_a")"
ip_a="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$env_a' ORDER BY rowid DESC LIMIT 1")"
ip_b="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$env_b' ORDER BY rowid DESC LIMIT 1")"
mac_a="$(sql "SELECT mac FROM network_attachments WHERE environment_id = '$env_a' ORDER BY rowid DESC LIMIT 1")"
mac_b="$(sql "SELECT mac FROM network_attachments WHERE environment_id = '$env_b' ORDER BY rowid DESC LIMIT 1")"
veth_a="$(sql "SELECT veth_name FROM network_attachments WHERE environment_id = '$env_a' ORDER BY rowid DESC LIMIT 1")"
idx_a="$(sql "SELECT veth_index FROM network_attachments WHERE environment_id = '$env_a' ORDER BY rowid DESC LIMIT 1")"

# Forged ARP and source from the authorized veth. Host root enters the netns
# because the workload drops NET_RAW.
before_arp="$(packets arp_spoof || true)"
arp_sent=no
if [[ -n "$pid_a" && -n "$mac_a" && -n "$ip_b" ]] && nsenter -t "$pid_a" -n python3 - <<PY
import socket, struct
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("eth0", 0))
dst = bytes.fromhex("ffffffffffff")
src = bytes.fromhex("${mac_a//:/}")
eth = dst + src + bytes.fromhex("0806")
arp = struct.pack("!HHBBH", 1, 0x0800, 6, 4, 1) + src + socket.inet_aton("10.255.255.1") + bytes(6) + socket.inet_aton("$ip_b")
s.send(eth + arp)
PY
then
  arp_sent=yes
fi
after_arp="$(packets arp_spoof || true)"
if [[ "$arp_sent" == yes ]] && is_uint "$before_arp" && is_uint "$after_arp" && [[ "$after_arp" -gt "$before_arp" ]]; then
  pass "VG-04 a forged ARP from a known veth increased the arp_spoof drop"
else
  fail "VG-04 forged ARP before=${before_arp:-missing} after=${after_arp:-missing}"
fi

before_term="$(packets bridge_forward || true)"
src_sent=no
if [[ -n "$pid_a" && -n "$mac_a" && -n "$ip_b" ]] && nsenter -t "$pid_a" -n python3 - <<PY
import socket, struct
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("eth0", 0))
src_mac = bytes.fromhex("${mac_a//:/}")
# Destination MAC unknown; broadcast is enough to enter the bridge.
dst_mac = bytes.fromhex("ffffffffffff")
eth = dst_mac + src_mac + bytes.fromhex("0800")
sip = socket.inet_aton("10.255.255.2")
dip = socket.inet_aton("$ip_b")
ip = struct.pack("!BBHHHBBH4s4s", 0x45, 0, 40, 0, 0, 64, 6, 0, sip, dip)
tcp = struct.pack("!HHLLBBHHH", 40000, 9, 0, 0, 5 << 4, 2, 1024, 0, 0)
s.send(eth + ip + tcp)
PY
then
  src_sent=yes
fi
sleep 0.5
after_term="$(packets bridge_forward || true)"
# Same-bridge frames never reach the inet managed_terminal drop. A forged
# source misses the identity accept and must hit the bridge forward drop.
if [[ "$src_sent" == yes ]] && is_uint "$before_term" && is_uint "$after_term" && [[ "$after_term" -gt "$before_term" ]]; then
  pass "VG-04 a forged source from a known veth was not delivered"
else
  fail "VG-04 forged source counters before=${before_term:-missing} after=${after_term:-missing}"
fi

# Sidecar isolation.
side="$(docker ps -q --filter "label=aic.environment_id=$env_a" --filter "label=aic.role=sidecar" | head -n 1)"
side_ip="$(docker inspect "$side" --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}')"
ctrl_nets="$(docker inspect "$wid_a" --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}')"
job=""
if cli job run --project "$proj" --env weba --log-max-bytes 4096 --idempotency-key nw-side -- timeout 3 bash -c "echo >/dev/tcp/${side_ip}/1" >/tmp/aic-nw-side.out 2>&1; then
  job="$(awk 'NR==1 {print $1}' /tmp/aic-nw-side.out)"
fi
until_true 20 job_done "$job" || true
side_state="$(job_state "$job")"
logs="$(cli job logs "$job" 2>/dev/null || true)"
if [[ -n "$job" && -n "$side_ip" && -n "$ctrl_nets" && "$ctrl_nets" != *aic-control* \
  && ( "$side_state" == FAILED || "$side_state" == TIMED_OUT ) && "$logs" != *'Connection refused'* ]]; then
  pass "VG-04 a workload packet to the sidecar was dropped"
else
  fail "VG-04 sidecar isolation nets=$ctrl_nets state=${side_state:-missing} logs=$logs"
fi

# Policy-update stream: forbidden traffic during a ruleset rebuild.
hit_log="$base/forbid.log"
ran_log="$base/forbid.ran"
: >"$hit_log"
: >"$ran_log"
forbid_once() {
  local key="$1" job state
  job=""
  if cli job run --project "$proj" --env weba --log-max-bytes 256 --idempotency-key "$key" -- timeout 1 bash -c 'echo >/dev/tcp/1.1.1.1/22' >/tmp/aic-nw-forbid.out 2>/dev/null; then
    job="$(awk 'NR==1 {print $1}' /tmp/aic-nw-forbid.out)"
  fi
  [[ -n "$job" ]] || return 0
  until_true 10 job_done "$job" || true
  state="$(job_state "$job")"
  job_done "$job" || return 0
  echo "$state" >>"$ran_log"
  if [[ "$state" == SUCCEEDED ]]; then
    echo succeeded >>"$hit_log"
  fi
}
(
  n=0
  while ((n < 20)); do
    forbid_once "nw-forbid-$n"
    n=$((n + 1))
  done
) &
forbid_pid="$!"
sleep 1
nft add rule inet "$FW_INET_TABLE" "$FW_INET_CHAIN" counter accept comment \"extra\" || true
sleep 8
wait "$forbid_pid" 2>/dev/null || true
# Delivery would show as a completed TCP handshake; timeout/drop is expected.
if [[ -s "$ran_log" ]] && grep -Eq 'FAILED|TIMED_OUT' "$ran_log" && ! grep -q succeeded "$hit_log"; then
  pass "VG-06 no forbidden packet was delivered during the policy update"
else
  fail "VG-06 a forbidden packet was delivered during the policy update"
fi

# Unplanned interface reuse.
note "VG-06 reuse before name=$veth_a ifindex=$idx_a mac=$mac_a ipv4=$ip_a"
bridge="$(sql "SELECT bridge_name FROM network_instances WHERE network_id = '$net' ORDER BY generation DESC LIMIT 1")"
lan_sub="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$net' ORDER BY generation DESC LIMIT 1")"
# Authorized control: the live veth still delivers the same peer packet.
auth_rc=0
auth_delivered=no
if [[ -n "$pid_a" && -n "$ip_b" ]]; then
  nsenter -t "$pid_a" -n timeout 2 bash -c "echo >/dev/tcp/${ip_b}/9" >/tmp/aic-nw-auth.out 2>&1 || auth_rc=$?
  if grep -q 'Connection refused' /tmp/aic-nw-auth.out || [[ "$auth_rc" == 0 ]]; then
    auth_delivered=yes
  fi
fi
note "VG-06 reuse authorized control delivered=$auth_delivered exit=$auth_rc"
# Continuous peer traffic from B to A while the interface is replaced.
(
  while true; do
    nsenter -t "$(docker inspect -f '{{.State.Pid}}' "$wid_b")" -n bash -c "echo >/dev/tcp/${ip_a}/9" >/dev/null 2>&1 || true
    sleep 0.05
  done
) &
peer_pid="$!"
if [[ -z "$veth_a" || -z "$bridge" || -z "$mac_a" || -z "$mac_b" || -z "$ip_a" || -z "$ip_b" || -z "$lan_sub" ]]; then
  fail "VG-06 unplanned interface reuse lacked attachment identity"
elif [[ "$auth_delivered" != yes ]]; then
  fail "VG-06 authorized control did not deliver the peer packet exit=${auth_rc} out=$(tr '\n' ' ' </tmp/aic-nw-auth.out)"
else
  ip link del "$veth_a" >/dev/null 2>&1 || true
  ip netns add aicreuse
  if ip link add "$veth_a" type veth peer name aicreuse0 \
    && ip link set "$veth_a" master "$bridge" \
    && ip link set "$veth_a" up \
    && ip link set aicreuse0 netns aicreuse \
    && ip netns exec aicreuse ip link set aicreuse0 up \
    && ip netns exec aicreuse ip link set aicreuse0 address "$mac_a" \
    && ip netns exec aicreuse ip addr add "$ip_a/32" dev aicreuse0 \
    && ip netns exec aicreuse ip route add "$lan_sub" dev aicreuse0 \
    && ip netns exec aicreuse ip neigh replace "$ip_b" lladdr "$mac_b" dev aicreuse0 nud permanent; then
    new_idx="$(cat "/sys/class/net/$veth_a/ifindex")"
    note "VG-06 reuse after name=$veth_a ifindex=$new_idx old=$idx_a"
    # Pause the background sender so its frames cannot move the drop
    # counter during the probe window.
    kill "$peer_pid" 2>/dev/null || true
    wait "$peer_pid" 2>/dev/null || true
    peer_pid=""
    # Same peer packet the old accept would have allowed. A /32 has no
    # connected route, so the namespace route and neighbor above are what
    # let the probe leave. Timeout alone is not a drop: the packet must
    # leave the replacement interface and move the bridge forward counter.
    before_reuse="$(packets bridge_forward || true)"
    tx_before="$(ip netns exec aicreuse cat /sys/class/net/aicreuse0/statistics/tx_packets 2>/dev/null || true)"
    reuse_rc=0
    ip netns exec aicreuse timeout 2 bash -c "echo >/dev/tcp/${ip_b}/9" >/tmp/aic-nw-reuse.out 2>&1 || reuse_rc=$?
    sleep 0.5
    after_reuse="$(packets bridge_forward || true)"
    tx_after="$(ip netns exec aicreuse cat /sys/class/net/aicreuse0/statistics/tx_packets 2>/dev/null || true)"
    note "VG-06 reuse probe exit=$reuse_rc tx=${tx_before:-missing}->${tx_after:-missing} bridge_forward before=${before_reuse:-missing} after=${after_reuse:-missing}"
    if [[ -z "$new_idx" || "$new_idx" == "$idx_a" ]]; then
      fail "VG-06 reused interface kept ifindex ${new_idx:-missing}"
    elif grep -q 'Connection refused' /tmp/aic-nw-reuse.out || [[ "$reuse_rc" == 0 ]]; then
      fail "VG-06 unplanned interface reuse delivered the old peer packet"
      nft list table bridge "$FW_BRIDGE_TABLE" >&2 || true
      nft list table inet "$FW_INET_TABLE" >&2 || true
    elif grep -Eq 'Network is unreachable|No route to host' /tmp/aic-nw-reuse.out || [[ "$reuse_rc" != 124 ]]; then
      fail "VG-06 unplanned interface reuse probe exit ${reuse_rc} out=$(tr '\n' ' ' </tmp/aic-nw-reuse.out)"
    elif ! is_uint "$tx_before" || ! is_uint "$tx_after" || [[ "$tx_after" -le "$tx_before" ]]; then
      fail "VG-06 unplanned interface reuse probe sent no packet tx=${tx_before:-missing}->${tx_after:-missing}"
    elif ! is_uint "$before_reuse" || ! is_uint "$after_reuse" || [[ "$after_reuse" -le "$before_reuse" ]]; then
      fail "VG-06 unplanned interface reuse drop counter before=${before_reuse:-missing} after=${after_reuse:-missing}"
      nft list table bridge "$FW_BRIDGE_TABLE" >&2 || true
    else
      pass "VG-06 unplanned interface reuse dropped the old peer packet"
    fi
  else
    fail "VG-06 the replacement interface was not created"
  fi
fi
kill "$peer_pid" 2>/dev/null || true
wait "$peer_pid" 2>/dev/null || true
ip link del "$veth_a" >/dev/null 2>&1 || true
ip netns del aicreuse >/dev/null 2>&1 || true

echo "network: $fails failed"
[[ "$fails" == 0 ]]
