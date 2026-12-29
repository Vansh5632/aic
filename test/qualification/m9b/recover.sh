#!/usr/bin/env bash
# VG-06 explicit bridge recover. Lab VM only.
# A missing bridge is rebuilt on its saved subnet. A replaced bridge stays
# refused until the test removes the foreign network. The platform never
# removes that foreign bridge.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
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

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
db = sqlite3.connect(sys.argv[1], timeout=5)
for row in db.execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))
db.commit()' "$db" "$1"
}
stop_daemon() {
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  pid=""
}
trap 'stop_daemon; ip link delete aicrecover >/dev/null 2>&1 || true; lab_reset' EXIT

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true

"$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17445 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >"$base/aicd.log" 2>&1 &
pid="$!"
if ! until_true 20 test -S "$base/aic.sock"; then
  fail "VG-06 recover aicd did not listen"
  cat "$base/aicd.log" >&2 || true
  echo "recover: $fails failed"
  exit 1
fi
pass "VG-06 recover aicd listened"

ws="$(cli workspace create recover --idempotency-key recover-ws | awk '{print $1}')"
proj="$(cli project create recover --workspace "$ws" --idempotency-key recover-proj | awk '{print $1}')"
net="$(cli network create --project "$proj" --name main --profile INTERNAL --idempotency-key recover-net | awk '{print $1}')"
lone="$(cli network create --project "$proj" --name lone --profile INTERNAL --idempotency-key recover-lone | awk '{print $1}')"
web="$(cli env create web --project "$proj" --idempotency-key recover-web | awk '{print $1}')"
cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key recover-web-cfg >/dev/null
cli network bind --project "$proj" --env "$web" --network "$net" --role SHARED >/dev/null
data_row="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 1000 --idempotency-key recover-data)"
data="$(awk '{print $1}' <<<"$data_row")"
data_gen="$(awk '{print $4}' <<<"$data_row")"
cli env bind "$web" --project "$proj" --resource "$data" --target /data --mode EXCLUSIVE_RW --generation "$data_gen" --idempotency-key recover-bind >/dev/null
if [[ -z "$proj" || -z "$net" || -z "$lone" || -z "$web" || -z "$data" ]]; then
  fail "VG-06 recover the fixture was not created"
  cat "$base/aicd.log" >&2 || true
  echo "recover: $fails failed"
  exit 1
fi

observed() { [[ "$(cli env get "$1" 2>/dev/null | awk 'NR==1 {print $4}')" == "$2" ]]; }
workload() { docker ps -q --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload"; }
running() { observed "$1" RUNNING && [[ "$(docker inspect -f '{{.State.Running}}' "$(workload "$1")" 2>/dev/null)" == true ]]; }
stopped() { observed "$1" STOPPED; }
docker_id() { sql "SELECT docker_id FROM network_instances WHERE network_id = '$1' ORDER BY generation DESC LIMIT 1"; }
generation() { sql "SELECT generation FROM network_resources WHERE id = '$1'"; }
quarantined() { sql "SELECT quarantined FROM network_resources WHERE id = '$1'"; }
open_bridge() { sql "SELECT count(*) FROM quarantine_records WHERE resource_id = '$1' AND reason IN ('drift','bridge_mismatch','bridge_unverified') AND state != 'RELEASED'"; }
containers() { docker ps -aq --filter "label=aic.environment_id=$1"; }
close_barrier() { sql "UPDATE maintenance_barrier SET closed = 1 WHERE id = 1" >/dev/null; }
open_barrier() { sql "UPDATE maintenance_barrier SET closed = 0 WHERE id = 1" >/dev/null; }

cli env start web --project "$proj" --idempotency-key recover-start >/dev/null
if until_true 60 running "$web"; then
  pass "VG-06 recover the connected environment started"
else
  fail "VG-06 recover the connected environment did not start"
  cli env get "$web" >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
if docker exec "$(workload "$web")" sh -c 'echo recover-marker >/data/marker && sync'; then
  pass "VG-06 recover the storage marker was written"
else
  fail "VG-06 recover the storage marker was not written"
fi

old_docker="$(docker_id "$net")"
old_gen="$(generation "$net")"
old_lone="$(docker_id "$lone")"
# Docker will not remove a network that still has endpoints. The running
# refusal uses an open bridge quarantine while the environment stays up.
sql "INSERT INTO quarantine_records (id, scope, resource_id, generation, reason, state, detected_at) VALUES ('recover-running', 'NETWORK', '$net', $old_gen, 'drift', 'REQUESTED', 't')"
sql "UPDATE network_resources SET quarantined = 1 WHERE id = '$net'"
if cli network recover "$net" --idempotency-key recover-running >/tmp/aic-recover-running.err 2>&1; then
  fail "VG-06 recover a running environment was accepted"
else
  pass "VG-06 recover a running environment is refused"
fi
check "VG-06 recover a running refusal left the generation" test "$(generation "$net")" = "$old_gen"
check "VG-06 recover a running refusal left the quarantine" test "$(quarantined "$net")" = 1

cli env stop web --project "$proj" --idempotency-key recover-stop >/dev/null
if ! until_true 60 stopped "$web"; then
  fail "VG-06 recover the environment did not stop"
  cli env get "$web" >&2 || true
fi
old_containers="$(containers "$web")"
docker network rm "$old_docker" >/dev/null
enforced() { [[ "$(sql "SELECT state FROM quarantine_records WHERE resource_id = '$net' AND reason = 'drift' AND state != 'RELEASED'")" == ENFORCED ]]; }
check "VG-06 recover a missing bridge is quarantined" until_true 15 enforced

close_barrier
if cli network recover "$net" --idempotency-key recover-barrier >/tmp/aic-recover-barrier.err 2>&1; then
  fail "VG-06 recover a closed barrier was accepted"
else
  pass "VG-06 recover a closed barrier is refused"
fi
open_barrier
check "VG-06 recover a closed barrier left the generation" test "$(generation "$net")" = "$old_gen"

saved_subnet="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$net' ORDER BY generation DESC LIMIT 1")"
ip link add aicrecover type dummy
ip link set aicrecover up
if ! ip route add "$saved_subnet" dev aicrecover; then
  fail "VG-06 recover the overlapping host route was not added"
fi
if cli network recover "$net" --idempotency-key recover-route >/tmp/aic-recover-route.err 2>&1; then
  fail "VG-06 recover an overlapping host route was accepted"
else
  pass "VG-06 recover an overlapping host route is refused"
fi
ip link delete aicrecover >/dev/null 2>&1 || true
check "VG-06 recover a host route refusal left the generation" test "$(generation "$net")" = "$old_gen"
check "VG-06 recover a host route refusal left the quarantine" test "$(open_bridge "$net")" != 0

if cli network recover "$net" --idempotency-key recover-missing >/tmp/aic-recover-missing.out 2>&1; then
  pass "VG-06 recover a missing bridge succeeded"
else
  fail "VG-06 recover a missing bridge failed"
  cat /tmp/aic-recover-missing.out >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
new_docker="$(docker_id "$net")"
check "VG-06 recover a missing bridge got a new Docker id" test -n "$new_docker" -a "$new_docker" != "$old_docker"
check "VG-06 recover a missing bridge kept the saved subnet" \
  test "$(sql "SELECT subnet FROM network_instances WHERE network_id = '$net' ORDER BY generation DESC LIMIT 1")" = "$saved_subnet"
check "VG-06 recover a missing bridge advanced the generation" test "$(generation "$net")" = "$((old_gen + 1))"
gone=1
for id in $old_containers; do
  docker inspect "$id" >/dev/null 2>&1 && gone=0
done
check "VG-06 recover a missing bridge removed the old containers" test "$gone" = 1
check "VG-06 recover a missing bridge released the quarantine" test "$(quarantined "$net")" = 0
check "VG-06 recover a missing bridge left the other network" test "$(docker_id "$lone")" = "$old_lone"
if until_true 60 running "$web" && docker exec "$(workload "$web")" grep -Fq recover-marker /data/marker; then
  pass "VG-06 recover a missing bridge left project storage in place"
else
  fail "VG-06 recover a missing bridge lost project storage"
  cli env get "$web" >&2 || true
fi

cli env stop web --project "$proj" --idempotency-key recover-stop-2 >/dev/null
until_true 60 stopped "$web" || fail "VG-06 recover the environment did not stop before the replacement"

lone_docker="$(docker_id "$lone")"
lone_gen="$(generation "$lone")"
lone_subnet="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$lone' ORDER BY generation DESC LIMIT 1")"
lone_bridge="$(sql "SELECT bridge_name FROM network_instances WHERE network_id = '$lone' ORDER BY generation DESC LIMIT 1")"
docker network rm "$lone_docker" >/dev/null
lone_enforced() { [[ "$(sql "SELECT state FROM quarantine_records WHERE resource_id = '$lone' AND reason = 'drift'")" == ENFORCED ]]; }
check "VG-06 recover a replaced bridge is quarantined" until_true 15 lone_enforced
if ! docker network create --driver bridge --subnet "$lone_subnet" --opt "com.docker.network.bridge.name=$lone_bridge" lone >/dev/null; then
  fail "VG-06 recover the foreign bridge was not created"
fi
if cli network recover "$lone" --idempotency-key recover-foreign >/tmp/aic-recover-foreign.err 2>&1; then
  fail "VG-06 recover a replaced bridge was accepted"
else
  pass "VG-06 recover a replaced bridge is refused"
fi
foreign_present() { docker network inspect lone >/dev/null; }
check "VG-06 recover a replaced bridge left the foreign network" foreign_present
check "VG-06 recover a replaced bridge left the generation" test "$(generation "$lone")" = "$lone_gen"
docker network rm lone >/dev/null
if cli network recover "$lone" --idempotency-key recover-replaced >/tmp/aic-recover-replaced.out 2>&1; then
  pass "VG-06 recover a replaced bridge succeeded after the foreign network was removed"
else
  fail "VG-06 recover a replaced bridge failed after the foreign network was removed"
  cat /tmp/aic-recover-replaced.out >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
check "VG-06 recover a replaced bridge got a new Docker id" test "$(docker_id "$lone")" != "$lone_docker"
check "VG-06 recover a replaced bridge released the quarantine" test "$(quarantined "$lone")" = 0

# A route conflict leaves the bridge in place, so it is the only quarantine.
# The bridge owns a connected route. A second metric lets both coexist.
route_enforced() { [[ "$(sql "SELECT state FROM quarantine_records WHERE resource_id = '$net' AND reason = 'route_conflict' AND state != 'RELEASED'")" == ENFORCED ]]; }
route_gen="$(generation "$net")"
ip link add aicrecover type dummy
ip link set aicrecover up
if ! ip route add "$saved_subnet" dev aicrecover metric 100; then
  fail "VG-06 recover the late host route was not added"
fi
check "VG-06 recover a late host route is quarantined" until_true 15 route_enforced
if cli network recover "$net" --idempotency-key recover-late-route >/tmp/aic-recover-late.err 2>&1; then
  fail "VG-06 recover a late host route was accepted while it was present"
else
  pass "VG-06 recover a late host route is refused while it is present"
fi
check "VG-06 recover a late host route refusal left the generation" test "$(generation "$net")" = "$route_gen"
ip link delete aicrecover >/dev/null 2>&1 || true
if cli network recover "$net" --idempotency-key recover-late-route-gone >/tmp/aic-recover-late.out 2>&1; then
  pass "VG-06 recover a route conflict succeeded after the route was removed"
else
  fail "VG-06 recover a route conflict failed after the route was removed"
  cat /tmp/aic-recover-late.out >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
check "VG-06 recover a route conflict released the quarantine" test "$(quarantined "$net")" = 0

echo "recover: $fails failed"
[[ "$fails" == 0 ]]
