#!/usr/bin/env bash
# ADR-0011: a runtime that ends without a stop request. Lab VM only.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
gpid=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
# check NAME COMMAND... prints one result line for the command.
check() {
  local name="$1"
  shift
  if "$@"; then pass "$name"; else fail "$name"; fi
}

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
gw_sock="$lab_run/gateway.sock"

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true

cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
for row in sqlite3.connect(sys.argv[1], timeout=5).execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))' "$db" "$1"
}

stop_all() {
  [[ -n "$gpid" ]] && kill "$gpid" 2>/dev/null && wait "$gpid" 2>/dev/null
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  gpid=""
  pid=""
}
trap stop_all EXIT

# The gateway runs under runuser, so killing that parent would leave it alive.
kill_all() {
  pkill -9 -x aic-gateway
  kill -9 "$pid"
  wait "$gpid" "$pid" 2>/dev/null
}

start_all() {
  rm -f "$base/aic.sock" "$gw_sock"
  "$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" --launcher "$dir/aic-launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s --job-uid 65534 --job-gid 65534 \
    --sidecar "$dir/aic-sidecar" --sidecar-image "$image" --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 \
    --sidecar-pids 64 --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17451 --ca-dir "$base/ca" \
    --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" --exposure-bridge-output-identity >>"$base/aicd.log" 2>&1 &
  pid=$!
  until_true 20 test -S "$base/aic.sock" || return 1
  runuser -u aic-gateway -- "$dir/aic-gateway" --control-socket "$gw_sock" --connect-timeout "$EXPOSURE_CONNECT_TIMEOUT" \
    --idle-timeout "$EXPOSURE_IDLE_TIMEOUT" --buffer-bytes "$EXPOSURE_BUFFER_BYTES" >>"$base/gateway.log" 2>&1 &
  gpid=$!
}

# until_true SECONDS COMMAND... polls twice a second.
until_true() {
  local n=$(($1 * 2))
  shift
  while ((n-- > 0)); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}

observed() { [[ "$(cli env get "$env_id" 2>/dev/null | awk 'NR==1 {print $4}')" == "$1" ]]; }
job_is() { [[ "$(cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}')" == "$2" ]]; }
exposure_is() { [[ "$(cli exposure get "$exp_id" 2>/dev/null | awk '{print $3}')" == "$1" ]]; }
workload() { docker ps -aq --no-trunc --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload"; }
started_at() { docker inspect -f '{{.State.StartedAt}}' "$(workload)"; }
status_says() { cli env status web --project "$proj" | grep -Fxq "$(printf 'stopped\t%s' "$1")"; }
attachment() { sql "SELECT $1 FROM network_attachments WHERE environment_id = '$env_id' ORDER BY rowid DESC LIMIT 1"; }
authorized() { [[ "$(attachment 'state, authorization')" == "ATTACHED	AUTHORIZED" ]]; }
attempts() { sql "SELECT count(*) FROM attempts WHERE job_id = '$1'"; }
run_job() { cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key "$1" -- "${@:2}" | awk '{print $1}'; }
start_env() { cli env start web --project "$proj" --idempotency-key "$1" >/dev/null && until_true 60 observed RUNNING && until_true 60 authorized; }

# stays_stopped is true when no new container start happens in ten seconds.
stays_stopped() {
  local before
  before="$(started_at)"
  sleep 10
  observed STOPPED && [[ "$(started_at)" == "$before" ]]
}

# The recorded interface must be the one the kernel has now.
veth_is_current() {
  local peer
  peer="$(nsenter -t "$(docker inspect -f '{{.State.Pid}}' "$(workload)")" -n ip -o link show eth0 | sed -n 's/.*eth0@if\([0-9]*\):.*/\1/p')"
  [[ -n "$peer" && "$(attachment veth_index)" == "$peer" ]]
}

# firewall_names is true when a platform rule names the address.
firewall_names() {
  { nft list table bridge "$FW_BRIDGE_TABLE" && nft list table inet "$FW_INET_TABLE"; } | grep -Fqw -- "$1"
}

serve() {
  local id
  id="$(workload)"
  docker cp "$dir/m8-serve" "$id:/m8-serve" >/dev/null && docker exec -d "$id" /m8-serve :3000
}
reachable() { curl -fsS --max-time 3 "http://127.0.0.1:$host_port/" >/dev/null 2>&1; }

check "ADR-0011 aicd started" start_all
ws="$(cli workspace create rt --idempotency-key rt-ws | awk '{print $1}')"
proj="$(cli project create rt --workspace "$ws" --idempotency-key rt-proj | awk '{print $1}')"
net_id="$(cli network create --project "$proj" --name rtnet --profile INTERNAL --idempotency-key rt-net | awk '{print $1}')"
env_id="$(cli env create web --project "$proj" --idempotency-key rt-env | awk '{print $1}')"
cli network bind --project "$proj" --env "$env_id" --network "$net_id" --role PRIVATE >/dev/null
cli network service --project "$proj" --env "$env_id" --network "$net_id" --port 3000 --protocol tcp --path / --alias web --success-status 200 >/dev/null
cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key rt-config >/dev/null
check "ADR-0011 the environment is running" start_env rt-start
serve
exposed="$(cli expose web 3000 --project "$proj" --idempotency-key rt-expose)"
exp_id="$(awk '{print $1}' <<<"$exposed")"
host_port="$(awk '{print $4}' <<<"$exposed" | awk -F: '{print $2}')"
check "ADR-0011 the exposed service is reachable" until_true 40 reachable

# 1. The container dies while a job runs.
job="$(run_job rt-job1 sleep 600)"
until_true 30 job_is "$job" RUNNING || fail "ADR-0011 the first job did not run"
old_ip="$(attachment ipv4)"
named_before=no
firewall_names "$old_ip" && named_before=yes
docker kill "$(workload)" >/dev/null
check "ADR-0006 gate 5 an ambiguous outcome becomes LOST" until_true 20 job_is "$job" LOST
check "ADR-0011 a dead container is recorded STOPPED" until_true 20 observed STOPPED
check "ADR-0011 status reports why the environment stopped" status_says "container exited with code 137"
check "ADR-0011 a dead container stays stopped in the same boot" stays_stopped
check "FR-84 the exposure of a dead container is not active" until_true 20 exposure_is UNAVAILABLE
if [[ "$named_before" == yes && "$(attachment state)" == DETACHED_VERIFIED ]] && ! firewall_names "$old_ip"; then
  pass "ADR-0011 the firewall no longer names the dead container"
else
  fail "ADR-0011 the firewall no longer names the dead container, before=$named_before"
fi

# 2. The owner starts it again in the same generation.
check "ADR-0011 an owner start runs the same container again" start_env rt-start2
check "ADR-0011 the restarted container has a current interface record" veth_is_current
job2="$(run_job rt-job2 echo again)"
check "ADR-0011 a job runs after a restart in the same generation" until_true 30 job_is "$job2" SUCCEEDED
if [[ "$(attempts "$job")" == 1 ]] && job_is "$job" LOST; then
  pass "FR-25 the lost attempt was not repeated"
else
  fail "FR-25 the lost attempt was not repeated"
fi
serve
check "ADR-0011 the exposure reaches the restarted container" until_true 60 reachable

# 3. A requested stop and start.
cli env stop web --project "$proj" --idempotency-key rt-stop >/dev/null
check "ADR-0011 a requested stop finishes" until_true 40 observed STOPPED
check "ADR-0011 a stop and start leaves the environment running" start_env rt-start3
job3="$(run_job rt-job3 echo third)"
check "ADR-0011 a job runs after a stop and start" until_true 30 job_is "$job3" SUCCEEDED

# A job killed at the memory limit is a failed job, and the runtime survives.
hog="$(run_job rt-hog tail /dev/zero)"
check "VG-08 a job killed at the memory limit is FAILED" until_true 40 job_is "$hog" FAILED
check "VG-08 the environment survives a job memory kill" observed RUNNING

# 4. The kernel kills the launcher at the memory limit. The scores make the
# kernel choose it instead of the job.
until_true 10 test -n "$(workload)"
launcher_pid="$(docker inspect -f '{{.State.Pid}}' "$(workload)")"
echo 1000 >"/proc/$launcher_pid/oom_score_adj"
# shellcheck disable=SC2016
job4="$(run_job rt-job4 sh -c 'sleep 3; exec tail /dev/zero')"
until_true 20 job_is "$job4" RUNNING
for child in $(cat "/proc/$launcher_pid/task/$launcher_pid/children" 2>/dev/null); do
  echo -1000 >"/proc/$child/oom_score_adj"
done
check "VG-08 the job of an OOM-killed launcher becomes LOST" until_true 40 job_is "$job4" LOST
if dmesg | grep -Eq "Memory cgroup out of memory: Killed process $launcher_pid "; then
  pass "VG-08 the kernel killed the launcher at the memory limit"
else
  fail "VG-08 the kernel killed the launcher at the memory limit"
  dmesg | grep -i "killed process" | tail -3
fi
check "VG-08 an OOM-killed launcher leaves the environment stopped" until_true 20 observed STOPPED
check "VG-08 status names the memory limit" status_says "container exited with code 137 after a memory limit kill"
check "VG-08 an OOM-killed launcher is not started again" stays_stopped

# 5. The launcher dies while aicd is down.
check "ADR-0011 the environment starts after the memory kill" start_env rt-start5
job5="$(run_job rt-job5 sleep 600)"
until_true 30 job_is "$job5" RUNNING || fail "ADR-0011 the fifth job did not run"
kill_all
kill -9 "$(docker inspect -f '{{.State.Pid}}' "$(workload)")"
check "ADR-0011 aicd restarted" start_all
if until_true 30 job_is "$job5" LOST && until_true 20 observed STOPPED && [[ "$(attempts "$job5")" == 1 ]]; then
  pass "ADR-0006 gate 9 aicd reconciles a launcher that exited while it was down"
else
  fail "ADR-0006 gate 9 aicd reconciles a launcher that exited while it was down"
fi

# 6. The container is removed behind the platform.
check "ADR-0011 the environment starts before the removal" start_env rt-start6
docker rm -f "$(workload)" >/dev/null
check "ADR-0011 a removed container is recorded STOPPED" until_true 20 observed STOPPED
check "ADR-0011 status reports the missing container" status_says "container is missing, recreate the environment"
cli env recreate web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key rt-recreate >/dev/null
recreated() { [[ "$(sql "SELECT max(generation) FROM runtime_instances WHERE environment_id = '$env_id'")" == 2 ]] && observed RUNNING; }
check "ADR-0011 recreate replaces a removed container" until_true 60 recreated

# 7. An environment that should be stopped keeps no sidecar.
docker kill "$(workload)" >/dev/null
until_true 20 observed STOPPED
cli env stop web --project "$proj" --idempotency-key rt-stop7 >/dev/null
no_sidecar() { [[ -z "$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=sidecar")" ]]; }
check "ADR-0011 a stop after the death also stops the sidecar" until_true 40 no_sidecar

[[ "$fails" == 0 ]] || tail -n 60 "$base/aicd.log"
echo "runtime gates: $fails failed"
[[ "$fails" == 0 ]]
