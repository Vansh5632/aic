#!/usr/bin/env bash
# ADR-0014 gates VG-07 through VG-14. Run this on the lab VM.
# GATES=VG-07 runs one gate. A missing slice, quota, or pressure result is a failure.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
aicd="$dir/aicd"
aic="$dir/aic"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
migrations="$dir/migrations"
image="${M6_IMAGE:-alpine:latest}"
sidecar_image="${M6_SIDECAR_IMAGE:-debian:bookworm-slim}"
# shellcheck disable=SC1091
source "$dir/pool-args.sh"

fails=0
selected=0
pid=""
socket=""
db=""
storage=""
import=""
ca=""
keep_storage=""
BURN_PID=""
two_gb=2147483648
small_mem=67108864

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

want() {
  [[ -z "${GATES:-}" ]] && return 0
  [[ ",${GATES}," == *",$1,"* ]]
}

sql() {
  python3 -c 'import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
rows=con.execute(sys.argv[2]).fetchall()
for row in rows:
    print("\t".join("" if col is None else str(col) for col in row))' "$db" "$1"
}

stop_burn() {
  if [[ -n "$BURN_PID" ]]; then
    kill -TERM -- "-$BURN_PID" 2>/dev/null || true
    kill "$BURN_PID" 2>/dev/null || true
    wait "$BURN_PID" 2>/dev/null || true
    BURN_PID=""
  fi
}

stop_daemon() {
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

remove_containers() {
  if [[ -n "${db:-}" && -f "$db" ]]; then
    ids="$(sql 'SELECT id FROM environments' 2>/dev/null || true)"
    for id in $ids; do
      docker ps -aq --filter "label=aic.environment_id=$id" | xargs -r docker rm -f >/dev/null 2>&1 || true
    done
  fi
}

cleanup() {
  stop_burn
  stop_daemon
  remove_containers
  if [[ -n "$storage" && -z "$keep_storage" ]]; then
    rm -rf "$storage" "$import" "$(dirname "$socket")" 2>/dev/null || true
  fi
}
trap cleanup EXIT

start_daemon() {
  local extra_env="${1:-}"
  stop_daemon
  local remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
  if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
    remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
  fi
  # shellcheck disable=SC2086
  env $extra_env "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17443 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    "${remap[@]}" "${AIC_POOL_ARGS[@]}" >/tmp/aic-m6-daemon.log 2>&1 &
  pid="$!"
  for _ in $(seq 1 50); do
    if [[ -S "$socket" ]] && kill -0 "$pid" 2>/dev/null; then
      sleep 0.5
      if kill -0 "$pid" 2>/dev/null; then
        return 0
      fi
      return 1
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

reset_daemon() {
  local extra="${1:-}"
  stop_burn
  stop_daemon
  remove_containers
  rm -f "$db" "$socket"
  rm -rf "$storage/resources" "$storage/quarantine" "$storage/staging"
  mkdir -p "$storage" "$import" "$ca"
  if ! start_daemon "$extra"; then
    fail "aicd did not listen"
    tail -n 40 /tmp/aic-m6-daemon.log >&2 || true
    return 1
  fi
  return 0
}

cli() { "$aic" --socket "$socket" "$@"; }

observed() { cli env status "$1" --project "$2" 2>/dev/null | awk 'NR==1 {print $4}'; }
desired() { cli env status "$1" --project "$2" 2>/dev/null | awk 'NR==1 {print $3}'; }
admission_of() { cli env status "$1" --project "$2" 2>/dev/null | awk '$1=="admission" {print $2}'; }
supervisor_of() { cli env status "$1" --project "$2" 2>/dev/null | awk '$1=="supervisor" {print $2}'; }
env_id() { cli env status "$1" --project "$2" 2>/dev/null | awk 'NR==1 {print $1}'; }
job_status() { cli job get "$1" 2>/dev/null | awk '{print $2}'; }

wait_observed() {
  local name="$1" project="$2" want="$3" tries="${4:-90}"
  for _ in $(seq 1 "$tries"); do
    [[ "$(observed "$name" "$project")" == "$want" ]] && return 0
    sleep 1
  done
  return 1
}

wait_admission() {
  local name="$1" project="$2" want="$3" tries="${4:-60}"
  for _ in $(seq 1 "$tries"); do
    [[ "$(admission_of "$name" "$project")" == "$want" ]] && return 0
    sleep 1
  done
  return 1
}

wait_job() {
  local id="$1" want="$2" tries="${3:-60}"
  for _ in $(seq 1 "$tries"); do
    [[ "$(job_status "$id")" == "$want" ]] && return 0
    sleep 1
  done
  return 1
}

wait_released() {
  local id="$1"
  for _ in $(seq 1 90); do
    [[ "$(sql "SELECT COUNT(*) FROM runtime_allocations WHERE environment_id = '$id' AND state != 'RELEASED'")" == "0" ]] && return 0
    sleep 1
  done
  return 1
}

new_project() {
  local ws proj
  ws="$(cli workspace create "$1" --idempotency-key "$3-ws" | awk '{print $1}')"
  proj="$(cli project create "$2" --workspace "$ws" --idempotency-key "$3-proj" | awk '{print $1}')"
  printf '%s' "$proj"
}

make_env() {
  cli env create "$2" --project "$1" --idempotency-key "$3-create" >/dev/null
  cli env config "$2" --project "$1" --image "$image" --cpu-millis "$4" --memory-bytes "$5" --pids "$6" --idempotency-key "$3-config" >/dev/null
}

workload_ids() {
  docker ps -aq --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload"
}

start_burn() {
  local seconds="$1" workers="$2" duty="${3:-1}"
  stop_burn
  python3 - "$seconds" "$workers" "$duty" <<'PY' &
import os, sys, time
seconds = float(sys.argv[1])
workers = int(sys.argv[2])
duty = float(sys.argv[3])
os.setpgrp()
end = time.time() + seconds
slice_s = 0.05
busy = slice_s * duty
def spin():
    while time.time() < end:
        if duty >= 1:
            continue
        mark = time.time()
        while time.time() - mark < busy:
            pass
        time.sleep(max(0.0, slice_s - busy))
for _ in range(max(0, workers - 1)):
    if os.fork() == 0:
        spin()
        os._exit(0)
spin()
PY
  BURN_PID="$!"
}

cpu_avg10() {
  awk '/^some/ {split($2, a, "="); printf "%d", a[2] + 0; found=1} END { if (!found) print -1 }' /proc/pressure/cpu 2>/dev/null || echo -1
}

hold_critical() {
  start_burn 90 4 1
  local high=""
  for _ in $(seq 1 40); do
    if [[ "$(cpu_avg10)" -ge 50 ]]; then
      high=1
      break
    fi
    sleep 1
  done
  if [[ -z "$high" ]]; then
    return 1
  fi
  sleep 12
  return 0
}

for bin in "$aicd" "$aic" "$launcher" "$sidecar"; do
  if [[ ! -x "$bin" ]]; then
    echo "FAIL missing $bin"
    echo "failures=1"
    exit 1
  fi
done
if ! docker info >/dev/null 2>&1; then
  echo "FAIL docker is not available"
  echo "failures=1"
  exit 1
fi
for tool in python3 git xfs_quota; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL missing $tool"
    echo "failures=1"
    exit 1
  fi
done

base="/var/lib/aic/m6-$$"
if mkdir -p "$base/storage" "$base/import" "$base/ca" 2>/dev/null; then
  storage="$base/storage"
  import="$base/import"
  ca="$base/ca"
else
  echo "FAIL cannot create $base on the XFS storage filesystem"
  echo "failures=1"
  exit 1
fi
socket="$base/aic.sock"
db="$base/aic.db"
fstype="$(findmnt -no FSTYPE -T "$storage" 2>/dev/null || true)"
if [[ "$fstype" != "xfs" ]]; then
  echo "FAIL storage root $storage is ${fstype:-unknown}, want xfs"
  echo "failures=1"
  exit 1
fi

pin_cgroup() {
  local target="$1" dest="$2" seconds="$3" end
  end=$((SECONDS + seconds))
  while (( SECONDS < end )); do
    if [[ -n "$target" ]]; then
      echo "$target" > "$dest/cgroup.procs" 2>/dev/null || true
    fi
    sleep 0.05
  done
}

# fork_bomb_script stays alive after pids.max is full. The parent is already in
# wait, and the child shell is the one BusyBox exits when it cannot fork.
fork_bomb_script() {
  printf '%s\n' 'sleep 300 & sp=$!; sh -c '"'"'i=0; while [ $i -lt 64 ]; do sh -c "sleep 300" & i=$((i+1)); done'"'"' & wait $sp'
}

# move_pid moves one host pid. A kernel refusal is fatal: the gate does not skip it.
move_pid() {
  local pid="$1" dest="$2"
  if ! echo "$pid" > "$dest/cgroup.procs" 2>/tmp/aic-m6-move.err; then
    return 1
  fi
  return 0
}

cgroup_rel_of() {
  local work_pid="$1"
  awk -F: '$1=="0" {print substr($3,2)}' "/proc/$work_pid/cgroup"
}

gate_vg07() {
  want VG-07 || return 0
  selected=1
  reset_daemon || return 0
  local proj
  proj="$(new_project lab demo m6-07)"
  make_env "$proj" web m6-07 200 "$small_mem" 32
  if ! cli env start web --project "$proj" --idempotency-key m6-07-start >/dev/null; then
    fail "small environment start was rejected"
  elif wait_observed web "$proj" RUNNING; then
    pass "small environment reached RUNNING"
  else
    fail "small environment did not reach RUNNING"
    return 0
  fi
  local id parent want_slice sidecar_parent work_pid cgroup_rel
  id="$(env_id web "$proj")"
  parent="$(docker ps -q --filter "label=aic.environment_id=$id" --filter "label=aic.role=workload" | head -n 1 | xargs -r docker inspect -f '{{.HostConfig.CgroupParent}}')"
  want_slice="platform-workload-${proj}.slice"
  if [[ "$parent" == "$want_slice" ]]; then
    pass "VG-07 workload cgroup parent is the project slice"
  else
    fail "VG-07 cgroup parent ${parent:-missing}, want $want_slice"
  fi
  sidecar_parent="$(docker ps -q --filter "label=aic.environment_id=$id" --filter "label=aic.role=sidecar" | head -n 1 | xargs -r docker inspect -f '{{.HostConfig.CgroupParent}}')"
  if [[ "$sidecar_parent" == "platform-control.slice" ]]; then
    pass "VG-07 sidecar cgroup parent is platform-control.slice"
  else
    fail "VG-07 sidecar parent ${sidecar_parent:-missing}"
  fi
  if [[ "$(systemctl show "$want_slice" -p ActiveState --value --no-pager 2>/dev/null || true)" == "active" ]]; then
    pass "VG-07 project slice exists"
  else
    fail "VG-07 project slice was not visible to systemd"
  fi
  work_pid="$(docker inspect -f '{{.State.Pid}}' "$(workload_ids "$id" | head -n 1)" 2>/dev/null || true)"
  cgroup_rel=""
  if [[ -n "$work_pid" && "$work_pid" != "0" && -r "/proc/$work_pid/cgroup" ]]; then
    cgroup_rel="$(cgroup_rel_of "$work_pid")"
  fi
  if [[ -n "$cgroup_rel" && "$cgroup_rel" == *"platform.slice"* && "$cgroup_rel" == *"$want_slice"* ]]; then
    pass "VG-07 workload cgroup is under the project slice"
  else
    fail "VG-07 workload cgroup path ${cgroup_rel:-missing}"
  fi

  local wrong="/sys/fs/cgroup/aic-m6-wrong-$$"
  mkdir -p "$wrong"
  # Enable no controllers in the destination. The root still lists them in
  # cgroup.controllers; the parent chain is what the verdict reads.
  if ! move_pid "$work_pid" "$wrong"; then
    fail "VG-07 the kernel refused the wrong-parent move: $(tr '\n' ' ' </tmp/aic-m6-move.err)"
    echo "failures=$fails"
    exit 1
  fi
  local moved_rel
  moved_rel="$(cgroup_rel_of "$work_pid")"
  if [[ "$moved_rel" == *"$want_slice"* || -z "$moved_rel" ]]; then
    fail "VG-07 wrong-parent move left the workload in ${moved_rel:-missing}"
    echo "failures=$fails"
    exit 1
  fi
  pin_cgroup "$work_pid" "$wrong" 20 &
  local pin=$!
  local job
  job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m6-07-wrong -- true || true)"
  local verdict="" state="" i live_pid
  for i in $(seq 1 40); do
    live_pid="$(docker inspect -f '{{.State.Pid}}' "$(workload_ids "$id" | head -n 1)" 2>/dev/null || true)"
    if [[ -n "$live_pid" && "$live_pid" != "0" ]]; then
      echo "$live_pid" > "$wrong/cgroup.procs" 2>/dev/null || true
      work_pid="$live_pid"
    fi
    verdict="$(sql "SELECT passed || ' ' || detail FROM enforcement_verdicts v JOIN runtime_allocations a ON a.id = v.allocation_id WHERE a.environment_id = '$id' ORDER BY v.created_at DESC LIMIT 1")"
    [[ "$verdict" == 0\ * ]] && break
    sleep 0.5
  done
  state="$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id' AND state != 'RELEASED' LIMIT 1")"
  if [[ "$verdict" == 0\ * && -n "$state" && "$(job_status "$job")" != "SUCCEEDED" ]]; then
    pass "VG-07 wrong parent fails verification and keeps the charge"
  else
    fail "VG-07 wrong parent verdict '${verdict:-missing}' charge '${state:-released}' job $(job_status "$job") cgroup $(cgroup_rel_of "$work_pid")"
    tail -n 30 /tmp/aic-m6-daemon.log >&2 || true
  fi
  kill "$pin" 2>/dev/null || true
  wait "$pin" 2>/dev/null || true

  if ! reset_daemon; then
    return 0
  fi
  proj="$(new_project lab demo2 m6-07b)"
  make_env "$proj" web m6-07b 200 "$small_mem" 32
  cli env start web --project "$proj" --idempotency-key m6-07b-start >/dev/null || true
  if ! wait_observed web "$proj" RUNNING; then
    fail "VG-07 second environment did not reach RUNNING"
    return 0
  fi
  id="$(env_id web "$proj")"
  work_pid="$(docker inspect -f '{{.State.Pid}}' "$(workload_ids "$id" | head -n 1)" 2>/dev/null || true)"
  cgroup_rel="$(cgroup_rel_of "$work_pid")"
  want_slice="platform-workload-${proj}.slice"
  local project_dir="/sys/fs/cgroup/${cgroup_rel%/*}"
  # The project slice is an ancestor of the scope. Walk up until the directory name is the project slice.
  while [[ "$(basename "$project_dir")" != "$want_slice" && "$project_dir" != "/sys/fs/cgroup" ]]; do
    project_dir="$(dirname "$project_dir")"
  done
  local bare="$project_dir/aic-m6-bare"
  local leaf="$bare/leaf"
  mkdir -p "$leaf"
  # The intermediate directory does not delegate controllers, so the leaf has
  # no memory.max, cpu.max, or pids.max. The project slice stays an ancestor.
  if ! move_pid "$work_pid" "$leaf"; then
    fail "VG-07 the kernel refused the missing-controller move: $(tr '\n' ' ' </tmp/aic-m6-move.err)"
    echo "failures=$fails"
    exit 1
  fi
  pin_cgroup "$work_pid" "$leaf" 20 &
  pin=$!
  job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m6-07b-job -- true || true)"
  verdict=""
  for i in $(seq 1 40); do
    live_pid="$(docker inspect -f '{{.State.Pid}}' "$(workload_ids "$id" | head -n 1)" 2>/dev/null || true)"
    if [[ -n "$live_pid" && "$live_pid" != "0" ]]; then
      echo "$live_pid" > "$leaf/cgroup.procs" 2>/dev/null || true
      work_pid="$live_pid"
    fi
    verdict="$(sql "SELECT passed || ' ' || detail FROM enforcement_verdicts v JOIN runtime_allocations a ON a.id = v.allocation_id WHERE a.environment_id = '$id' ORDER BY v.created_at DESC LIMIT 1")"
    [[ "$verdict" == "0 missing controller" ]] && break
    sleep 0.5
  done
  state="$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id' AND state != 'RELEASED' LIMIT 1")"
  if [[ "$verdict" == "0 missing controller" && -n "$state" && "$(job_status "$job")" != "SUCCEEDED" ]]; then
    pass "VG-07 missing controller fails verification and keeps the charge"
  else
    fail "VG-07 missing controller verdict '${verdict:-missing}' charge '${state:-released}' cgroup $(cgroup_rel_of "$work_pid")"
    tail -n 30 /tmp/aic-m6-daemon.log >&2 || true
  fi
  kill "$pin" 2>/dev/null || true
  wait "$pin" 2>/dev/null || true
}

gate_vg08() {
  want VG-08 || return 0
  selected=1
  reset_daemon || return 0
  local proj
  proj="$(new_project lab demo m6-08)"
  make_env "$proj" web m6-08 200 "$small_mem" 32
  cli env start web --project "$proj" --idempotency-key m6-08-start >/dev/null || true
  if ! wait_observed web "$proj" RUNNING; then
    fail "VG-08 environment did not reach RUNNING"
    return 0
  fi
  local id work_pid cgroup_rel cgroup_dir
  id="$(env_id web "$proj")"
  work_pid="$(docker inspect -f '{{.State.Pid}}' "$(workload_ids "$id" | head -n 1)" 2>/dev/null || true)"
  cgroup_rel="$(cgroup_rel_of "$work_pid")"
  cgroup_dir="/sys/fs/cgroup/${cgroup_rel}"
  if [[ -f "$cgroup_dir/memory.max" && "$(cat "$cgroup_dir/memory.max")" == "$small_mem" && "$(cat "$cgroup_dir/pids.max")" == "32" && "$(cat "$cgroup_dir/memory.swap.max")" == "0" ]]; then
    pass "VG-08 memory, pid, and swap limits match the reservation"
  else
    fail "VG-08 limit files under ${cgroup_dir:-missing}"
  fi
  local cpu_file cpu_quota cpu_period cpu_millis
  cpu_file="$(cat "$cgroup_dir/cpu.max" 2>/dev/null || true)"
  cpu_quota="${cpu_file%% *}"
  cpu_period="${cpu_file##* }"
  if [[ "$cpu_quota" =~ ^[0-9]+$ && "$cpu_period" =~ ^[0-9]+$ && "$cpu_period" != "0" ]]; then
    cpu_millis="$((cpu_quota * 1000 / cpu_period))"
    if [[ "$cpu_millis" == "200" ]]; then
      pass "VG-08 cpu.max matches the reserved 200 millis"
    else
      fail "VG-08 cpu.max is $cpu_file ($cpu_millis millis)"
    fi
  else
    fail "VG-08 cpu.max is ${cpu_file:-missing}"
  fi
  local job canceled
  job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m6-08-sleep -- sleep 30 || true)"
  if [[ -n "$job" ]]; then
    cli job cancel "$job" --idempotency-key m6-08-cancel >/tmp/aic-m6-cancel.out 2>&1 || true
    if wait_job "$job" CANCELED 45; then
      pass "VG-08 job cancel finished"
    else
      fail "VG-08 job cancel stayed $(job_status "$job")"
    fi
    if docker ps -q --filter "label=aic.environment_id=$id" --filter "label=aic.role=sidecar" | grep -q .; then
      pass "VG-08 sidecar is still running after cancel"
    else
      fail "VG-08 sidecar is not running after cancel"
    fi
  else
    fail "VG-08 could not submit the cancel job"
  fi

  job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m6-08-bomb -- sh -c "$(fork_bomb_script)" || true)"
  sleep 2
  if [[ -n "$job" ]]; then
    cli job cancel "$job" --idempotency-key m6-08-bomb-cancel >/dev/null 2>&1 || true
    if wait_job "$job" CANCELED 45; then
      pass "VG-08 fork bomb cancel finished"
    else
      fail "VG-08 fork bomb cancel stayed $(job_status "$job")"
    fi
  else
    fail "VG-08 could not submit the fork bomb"
  fi

  job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m6-08-pause -- sleep 120 || true)"
  sleep 2
  local cid saw=0 running
  cid="$(workload_ids "$id" | head -n 1)"
  if [[ -n "$job" && -n "$cid" ]] && docker pause "$cid" >/dev/null 2>&1; then
    cli job cancel "$job" --idempotency-key m6-08-pause-cancel >/dev/null 2>&1 || true
    for _ in $(seq 1 80); do
      running="$(docker inspect -f '{{.State.Running}}' "$cid" 2>/dev/null || echo missing)"
      [[ "$running" == "false" ]] && saw=1
      [[ "$saw" == 1 && "$(job_status "$job")" == "CANCELED" ]] && break
      sleep 0.5
    done
    if [[ "$saw" == 1 && "$(job_status "$job")" == "CANCELED" ]]; then
      pass "VG-08 launcher attach failure stopped the workload"
    else
      fail "VG-08 launcher fallback saw_stop=$saw job=$(job_status "$job")"
    fi
    if docker ps -q --filter "label=aic.environment_id=$id" --filter "label=aic.role=sidecar" | grep -q .; then
      pass "VG-08 sidecar is still running after the launcher fallback"
    else
      fail "VG-08 sidecar is not running after the launcher fallback"
    fi
    if [[ "$(desired web "$proj")" == "RUNNING" ]]; then
      pass "VG-08 desired state stays RUNNING after the launcher fallback"
    else
      fail "VG-08 desired state is $(desired web "$proj")"
    fi
  else
    fail "VG-08 could not pause the workload"
  fi

  cli env delete web --project "$proj" --idempotency-key m6-08-del >/dev/null || true
  wait_released "$id" || true
  make_env "$proj" burn m6-08-burn 1400 "$small_mem" 64
  cli env start burn --project "$proj" --idempotency-key m6-08-burn-start >/dev/null || true
  if wait_observed burn "$proj" RUNNING; then
    cli job run --project "$proj" --env burn --log-max-bytes 4096 --idempotency-key m6-08-burn-job -- sh -c 'while true; do :; done' >/dev/null 2>&1 || true
    sleep 2
    if [[ "$(supervisor_of burn "$proj")" == "connected" ]]; then
      pass "VG-08 control slice still answers while the workload burns"
    else
      fail "VG-08 supervisor was $(supervisor_of burn "$proj")"
    fi
  else
    fail "VG-08 burn environment did not reach RUNNING"
  fi
  local burn_id
  burn_id="$(env_id burn "$proj")"
  cli env delete burn --project "$proj" --idempotency-key m6-08-burn-del >/dev/null || true
  wait_released "$burn_id" || true

  local slice="platform-workload-${proj}.slice" ceiling one two three
  make_env "$proj" one m6-08-one 100 "$two_gb" 32
  make_env "$proj" two m6-08-two 100 "$two_gb" 32
  make_env "$proj" three m6-08-three 100 "$two_gb" 32
  cli env start one --project "$proj" --idempotency-key m6-08-one-start >/dev/null || true
  cli env start two --project "$proj" --idempotency-key m6-08-two-start >/dev/null || true
  cli env start three --project "$proj" --idempotency-key m6-08-three-start >/dev/null || true
  # Delete only after the admitted environments are running. A reservation that
  # is still RESERVED on an ABSENT environment has no container to verify, and
  # the ledger does not release that row.
  if ! wait_observed one "$proj" RUNNING || ! wait_observed two "$proj" RUNNING; then
    fail "VG-08 admitted environments did not reach RUNNING ($(observed one "$proj") $(observed two "$proj"))"
    return 0
  fi
  ceiling="$(systemctl show "$slice" -p MemoryMax --value --no-pager 2>/dev/null || true)"
  if [[ "$ceiling" == "$WORKLOAD_MEMORY_BYTES" ]] && wait_admission three "$proj" WAITING_CAPACITY && [[ "$(sql "SELECT COUNT(*) FROM runtime_allocations WHERE state != 'RELEASED' AND memory_bytes = $two_gb")" == "2" ]]; then
    pass "VG-08 project slice ceiling bounds two environments"
  else
    fail "VG-08 slice MemoryMax ${ceiling:-missing} third $(admission_of three "$proj")"
  fi
  for name in one two three; do
    local gone
    gone="$(env_id "$name" "$proj")"
    cli env delete "$name" --project "$proj" --idempotency-key "m6-08-del-$name" >/dev/null || true
    [[ -n "$gone" ]] && wait_released "$gone" || true
  done

  make_env "$proj" again m6-08-again 100 "$small_mem" 16
  cli env start again --project "$proj" --idempotency-key m6-08-again-start >/tmp/aic-m6-again.out 2>&1 || true
  if ! wait_observed again "$proj" RUNNING; then
    fail "VG-08 recreate environment did not reach RUNNING ($(observed again "$proj") $(admission_of again "$proj") charges $(sql "SELECT COALESCE(SUM(memory_bytes),0) FROM runtime_allocations WHERE state != 'RELEASED'"))"
    tail -n 20 /tmp/aic-m6-daemon.log >&2 || true
    return 0
  fi
  local again_id
  again_id="$(env_id again "$proj")"
  stop_daemon
  if ! start_daemon AIC_FAILPOINT=after_allocation_commit; then
    fail "VG-08 recreate failpoint daemon did not listen"
    return 0
  fi
  cli env recreate again --project "$proj" --image "$image" --cpu-millis 100 --memory-bytes 134217728 --pids 16 --idempotency-key m6-08-recreate >/dev/null 2>&1 || true
  local charged=""
  for _ in $(seq 1 20); do
    charged="$(sql "SELECT COUNT(*) FROM runtime_allocations WHERE environment_id = '$again_id' AND state != 'RELEASED'")"
    [[ "$charged" == "2" ]] && break
    sleep 1
  done
  local old_running
  old_running="$(docker ps -aq --filter "label=aic.environment_id=$again_id" --filter "label=aic.role=workload" | wc -l | tr -d ' ')"
  if [[ "$charged" == "2" && "$old_running" != "0" ]]; then
    pass "VG-08 failed recreate left both generations charged"
  else
    fail "VG-08 recreate charges ${charged:-0} containers ${old_running:-0}"
  fi
}

storage_create() {
  cli storage create --project "$1" --kind DATA --bytes "$2" --inodes "$3" --idempotency-key "$4" 2>/dev/null || true
}

xfs_hard() {
  # -n keeps the '#' prefix. The numeric block column is 1KiB units:
  # a 1 MiB quota is reported as hard 1024, and the human report shows 1M.
  local mount
  mount="$(findmnt -no TARGET -T "$storage")"
  xfs_quota -x -c "report -p -N -n $2" "$mount" 2>/dev/null | awk -v id="#$1" '$1 == id { print $4; exit }'
}

xfs_used() {
  local mount
  mount="$(findmnt -no TARGET -T "$storage")"
  xfs_quota -x -c "report -p -N -n -b" "$mount" 2>/dev/null | awk -v id="#$1" '$1 == id { print $2; exit }'
}

# xfs_projid_of reads the project id the kernel stored on an XFS inode.
# A non-XFS path has no project id; the caller treats that as outside the quota.
xfs_projid_of() {
  python3 -c 'import fcntl, os, struct, sys
path = sys.argv[1]
try:
    fd = os.open(path, os.O_RDONLY)
except OSError:
    raise SystemExit
try:
    buf = fcntl.ioctl(fd, 0x801c581f, bytes(28))
except OSError:
    raise SystemExit
finally:
    os.close(fd)
print(struct.unpack_from("I", buf, 12)[0])' "$1"
}

gate_vg09() {
  want VG-09 || return 0
  selected=1
  reset_daemon || return 0
  local proj
  proj="$(new_project quota quota m6-09)"
  make_env "$proj" box m6-09 100 "$small_mem" 32
  cli env start box --project "$proj" --idempotency-key m6-09-start >/dev/null || true
  wait_observed box "$proj" RUNNING || true
  local q1 q2 id1 id2 p1 p2
  q1="$(storage_create "$proj" 1048576 100 m6-09-q1)"
  q2="$(storage_create "$proj" 1048576 1000 m6-09-q2)"
  id1="$(echo "$q1" | awk 'NR==1 {print $1}')"
  id2="$(echo "$q2" | awk 'NR==1 {print $1}')"
  p1="$(sql "SELECT xfs_projid FROM storage_resources WHERE id = '$id1'")"
  p2="$(sql "SELECT xfs_projid FROM storage_resources WHERE id = '$id2'")"
  if [[ -n "$p1" && -n "$p2" && "$p1" != "$p2" ]]; then
    pass "VG-09 resources received different projids"
  else
    fail "VG-09 projids ${p1:-missing} and ${p2:-missing}"
  fi
  if [[ -n "$id1" && -d "$storage/resources/$id1/payload" ]]; then
    if dd if=/dev/zero of="$storage/resources/$id1/payload/big" bs=1024 count=2048 status=none 2>/tmp/aic-m6-dd.err; then
      fail "VG-09 a write past the byte quota succeeded"
    else
      pass "VG-09 filling the byte quota failed the write"
    fi
    if echo ok > "$storage/resources/$id2/payload/ok" 2>/dev/null; then
      pass "VG-09 the other resource stayed writable"
    else
      fail "VG-09 the second resource rejected a small write"
    fi
  else
    fail "VG-09 resource directory was not published"
  fi
  local before after
  before="$(sql "SELECT state FROM storage_quota_reservations WHERE resource_id = '$id1'")"
  cli env stop box --project "$proj" --idempotency-key m6-09-stop >/dev/null || true
  after="$(sql "SELECT state FROM storage_quota_reservations WHERE resource_id = '$id1'")"
  if [[ "$before" == "ACTIVE" && "$after" == "ACTIVE" ]]; then
    pass "VG-09 the storage reservation survives environment stop"
  else
    fail "VG-09 reservation $before then $after"
  fi
  cli env start box --project "$proj" --idempotency-key m6-09-restart >/dev/null || true
  wait_observed box "$proj" RUNNING || true
  after="$(sql "SELECT state FROM storage_quota_reservations WHERE resource_id = '$id1'")"
  if [[ "$after" == "ACTIVE" ]]; then
    pass "VG-09 the storage reservation survives environment start"
  else
    fail "VG-09 reservation after start is ${after:-missing}"
  fi

  local qn idn pn inode_failed
  qn="$(storage_create "$proj" 1048576 8 m6-09-inodes)"
  idn="$(echo "$qn" | awk 'NR==1 {print $1}')"
  pn="$(sql "SELECT xfs_projid FROM storage_resources WHERE id = '$idn'")"
  inode_failed=0
  if [[ -n "$idn" && -d "$storage/resources/$idn/payload" ]]; then
    local n
    for n in $(seq 1 64); do
      if ! touch "$storage/resources/$idn/payload/n$n" 2>/dev/null; then
        inode_failed=1
        break
      fi
    done
  fi
  if [[ "$inode_failed" == 1 ]]; then
    pass "VG-09 filling the inode quota failed the write"
  else
    fail "VG-09 inode quota did not reject a write"
  fi
  if echo ok > "$storage/resources/$id2/payload/after-inode" 2>/dev/null; then
    pass "VG-09 the other resource stayed writable after the inode write"
  else
    fail "VG-09 the second resource rejected a write after the inode test"
  fi
  local byte_hard inode_hard byte_quota inode_quota
  byte_quota="$(sql "SELECT byte_quota FROM storage_quota_reservations WHERE resource_id = '$idn' AND state != 'RELEASED'")"
  inode_quota="$(sql "SELECT inode_quota FROM storage_quota_reservations WHERE resource_id = '$idn' AND state != 'RELEASED'")"
  byte_hard="$(xfs_hard "$pn" -b)"
  inode_hard="$(xfs_hard "$pn" -i)"
  if [[ -n "$byte_hard" && -n "$inode_hard" && $((byte_hard * 1024)) -eq "$byte_quota" && "$inode_hard" == "$inode_quota" ]]; then
    pass "VG-09 xfs report matches the charged quota"
  else
    fail "VG-09 xfs projid ${pn:-missing} bytes ${byte_hard:-missing}*512 want $byte_quota inodes ${inode_hard:-missing} want $inode_quota"
  fi

  local gen1 released p3
  gen1="$(echo "$q1" | awk 'NR==1 {print $4}')"
  cli storage delete "$id1" --project "$proj" --generation "$gen1" --idempotency-key m6-09-del1 >/dev/null 2>&1 || true
  released="$(sql "SELECT state FROM storage_quota_reservations WHERE resource_id = '$id1'")"
  local third id3
  third="$(storage_create "$proj" 1048576 100 m6-09-q3)"
  id3="$(echo "$third" | awk 'NR==1 {print $1}')"
  p3="$(sql "SELECT xfs_projid FROM storage_resources WHERE id = '$id3'")"
  if [[ "$released" == "RELEASED" && -n "$p3" && "$p3" != "$p1" && "$p3" != "$p2" ]]; then
    pass "VG-09 purge released the charge and did not reuse the projid"
  else
    fail "VG-09 release state ${released:-missing}, third projid ${p3:-missing}"
  fi
  byte_hard="$(xfs_hard "$p1" -b)"
  if [[ -z "$byte_hard" || "$byte_hard" == "0" ]]; then
    pass "VG-09 purge cleared the xfs charge"
  else
    fail "VG-09 projid $p1 still reports byte hard $byte_hard"
  fi

  # ADR-0014 D10: the container writable layer is outside the resource projid
  # and has no M6 quota. Measure that independence. Do not invent a bound.
  local layer layer_id layer_cid layer_proj layer_gen used_before used_after
  local upper layer_file bound_file layer_fs storage_fs layer_projid bound_projid
  layer="$(storage_create "$proj" 1048576 100 m6-09-layer)"
  layer_id="$(echo "$layer" | awk 'NR==1 {print $1}')"
  layer_gen="$(echo "$layer" | awk 'NR==1 {print $4}')"
  layer_proj="$(sql "SELECT xfs_projid FROM storage_resources WHERE id = '$layer_id'")"
  layer_cid="$(cli env create layer --project "$proj" --idempotency-key m6-09-layer-create | awk '{print $1}')"
  cli env config layer --project "$proj" --image "$image" --cpu-millis 100 --memory-bytes "$small_mem" --pids 32 --idempotency-key m6-09-layer-config >/dev/null || true
  if [[ -z "$layer_id" || -z "$layer_proj" || -z "$layer_cid" ]] \
    || ! cli env bind "$layer_cid" --project "$proj" --resource "$layer_id" --target /data --mode EXCLUSIVE_RW --generation "$layer_gen" --idempotency-key m6-09-layer-bind >/dev/null; then
    fail "VG-09 writable-layer fixture did not bind resource=${layer_id:-missing} projid=${layer_proj:-missing}"
    return 0
  fi
  cli env start layer --project "$proj" --idempotency-key m6-09-layer-start >/dev/null || true
  if ! wait_observed layer "$proj" RUNNING; then
    fail "VG-09 writable-layer environment did not reach RUNNING"
    return 0
  fi
  layer_cid="$(workload_ids "$layer_cid" | head -n 1)"
  used_before="$(xfs_used "$layer_proj")"
  if [[ -z "$layer_cid" ]] || ! docker exec "$layer_cid" sh -c 'echo bound > /data/aic-bound'; then
    fail "VG-09 bind-mount write failed cid=${layer_cid:-missing}"
    return 0
  fi
  sync -f "$storage/resources/$layer_id/payload/aic-bound" 2>/dev/null || sync
  bound_file="$storage/resources/$layer_id/payload/aic-bound"
  bound_projid="$(xfs_projid_of "$bound_file")"
  used_after=""
  for _ in $(seq 1 20); do
    used_after="$(xfs_used "$layer_proj")"
    [[ -n "$used_before" && -n "$used_after" && "$used_after" -gt "$used_before" ]] && break
    sleep 0.25
  done
  if [[ ! -f "$bound_file" || "$bound_projid" != "$layer_proj" ]]; then
    fail "VG-09 bind-mount file projid ${bound_projid:-missing} want $layer_proj"
    return 0
  fi
  if [[ -z "$used_before" || -z "$used_after" || "$used_after" -le "$used_before" ]]; then
    fail "VG-09 bind-mount write did not charge projid $layer_proj used ${used_before:-missing}->${used_after:-missing}"
    return 0
  fi
  if ! docker exec "$layer_cid" sh -c 'dd if=/dev/zero of=/tmp/aic-writable-layer bs=1024 count=64 >/dev/null 2>&1'; then
    fail "VG-09 writable-layer write failed"
    return 0
  fi
  upper="$(docker inspect -f '{{index .GraphDriver.Data "UpperDir"}}' "$layer_cid" 2>/dev/null || true)"
  layer_file="${upper}/tmp/aic-writable-layer"
  storage_fs="$(findmnt -no SOURCE -T "$storage" 2>/dev/null || true)"
  layer_fs=""
  layer_projid=""
  if [[ -n "$upper" && -f "$layer_file" ]]; then
    layer_fs="$(findmnt -no SOURCE -T "$layer_file" 2>/dev/null || true)"
    layer_projid="$(xfs_projid_of "$layer_file")"
  fi
  used_before="$used_after"
  used_after="$(xfs_used "$layer_proj")"
  if [[ -n "$upper" && -f "$layer_file" && "$layer_file" != "$storage/resources/$layer_id/"* \
    && -n "$storage_fs" && -n "$layer_fs" \
    && ( "$layer_fs" != "$storage_fs" || ( -n "$layer_projid" && "$layer_projid" != "$layer_proj" ) ) \
    && -n "$used_after" && "$used_after" == "$used_before" ]]; then
    if docker exec "$layer_cid" sh -c 'dd if=/dev/zero of=/tmp/aic-writable-layer-2 bs=1024 count=64 >/dev/null 2>&1' \
      && [[ "$(xfs_used "$layer_proj")" == "$used_after" ]]; then
      pass "VG-09 the container writable layer is outside the storage projid"
    else
      fail "VG-09 writable-layer write changed projid $layer_proj used from $used_after to $(xfs_used "$layer_proj")"
    fi
  else
    fail "VG-09 writable layer upper=${upper:-missing} file=${layer_file:-missing} fs=${layer_fs:-missing} storage_fs=${storage_fs:-missing} projid=${layer_projid:-none} want-not $layer_proj used ${used_before:-missing}->${used_after:-missing}"
  fi
}

checksum_file() {
  sha256sum "$1" | awk 'NF { print $1; found = 1 } END { exit !found }'
}

gate_vg10() {
  want VG-10 || return 0
  selected=1
  reset_daemon || return 0
  local proj
  proj="$(new_project lab press m6-10)"
  local repo="$import/m6-origin"
  rm -rf "$repo"
  mkdir -p "$repo"
  git -C "$repo" init -q
  git -C "$repo" config user.email aic@example.com
  git -C "$repo" config user.name aic
  echo payload > "$repo/a.txt"
  git -C "$repo" add a.txt
  git -C "$repo" commit -q -m a
  local obj prefix rest git_row git_id data_row data_id
  obj="$(git -C "$repo" rev-parse HEAD)"
  prefix="${obj:0:2}"
  rest="${obj:2}"
  git_row="$(cli storage create --project "$proj" --kind SOURCE_TREE --import "$repo" --bytes 10485760 --inodes 1000 --idempotency-key m6-10-git 2>/tmp/aic-m6-git.err || true)"
  git_id="$(echo "$git_row" | awk 'NR==1 {print $1}')"
  data_row="$(storage_create "$proj" 1048576 100 m6-10-data)"
  data_id="$(echo "$data_row" | awk 'NR==1 {print $1}')"
  echo kept > "$storage/resources/$data_id/payload/kept"
  local data_sum git_sum
  data_sum="$(checksum_file "$storage/resources/$data_id/payload/kept" || true)"
  git_sum="$(checksum_file "$storage/resources/$git_id/payload/.git/objects/$prefix/$rest" || true)"
  if [[ -z "$data_sum" || -z "$git_sum" ]]; then
    fail "VG-10 could not checksum the storage payload or the git object (${git_id:-no resource}; $(tr '\n' ' ' </tmp/aic-m6-git.err))"
    return 0
  fi
  make_env "$proj" kept m6-10-kept 100 "$small_mem" 32
  make_env "$proj" next m6-10-next 100 "$small_mem" 32
  make_env "$proj" bomb m6-10-bomb 100 "$small_mem" 32
  cli env start kept --project "$proj" --idempotency-key m6-10-kept-start >/dev/null || true
  cli env start bomb --project "$proj" --idempotency-key m6-10-bomb-start >/dev/null || true
  if ! wait_observed kept "$proj" RUNNING || ! wait_observed bomb "$proj" RUNNING; then
    fail "VG-10 environments did not reach RUNNING"
    return 0
  fi
  local sleep_job bomb_job jobs_before
  sleep_job="$(cli job run --project "$proj" --env kept --log-max-bytes 4096 --idempotency-key m6-10-sleep -- sleep 120 || true)"
  bomb_job="$(cli job run --project "$proj" --env bomb --log-max-bytes 4096 --idempotency-key m6-10-bomb-job -- sh -c "$(fork_bomb_script)" || true)"
  sleep 2
  local extra extra_id extra_gen
  extra="$(storage_create "$proj" 1048576 100 m6-10-extra)"
  extra_id="$(echo "$extra" | awk 'NR==1 {print $1}')"
  extra_gen="$(echo "$extra" | awk 'NR==1 {print $4}')"
  if ! hold_critical; then
    fail "VG-10 cpu pressure stayed below the fixture; $(head -n 1 /proc/pressure/cpu 2>/dev/null || echo 'no pressure file')"
    stop_burn
    return 0
  fi
  cli env start next --project "$proj" --idempotency-key m6-10-next-start >/dev/null || true
  if wait_admission next "$proj" WAITING_PRESSURE; then
    pass "VG-10 critical pressure holds a new start"
  else
    fail "VG-10 start class is $(admission_of next "$proj")"
  fi
  jobs_before="$(sql "SELECT COUNT(*) FROM jobs WHERE environment_id = '$(env_id kept "$proj")'")"
  local rejected
  rejected="$(cli job run --project "$proj" --env kept --log-max-bytes 4096 --idempotency-key m6-10-reject -- true || true)"
  if [[ -z "$rejected" && "$(sql "SELECT COUNT(*) FROM jobs WHERE environment_id = '$(env_id kept "$proj")'")" == "$jobs_before" ]]; then
    pass "VG-10 critical pressure rejects a new job"
  else
    fail "VG-10 job submit returned ${rejected:-empty}"
  fi
  if [[ -n "$sleep_job" ]]; then
    cli job cancel "$sleep_job" --idempotency-key m6-10-cancel >/dev/null 2>&1 || true
    if wait_job "$sleep_job" CANCELED 45; then
      pass "VG-10 cancel finished during critical pressure"
    else
      fail "VG-10 cancel stayed $(job_status "$sleep_job")"
    fi
  else
    fail "VG-10 could not submit the sleep job"
  fi
  local purged
  purged="$(cli storage delete "$extra_id" --project "$proj" --generation "$extra_gen" --idempotency-key m6-10-del 2>/dev/null || true)"
  if [[ "$(echo "$purged" | awk '{print $3}')" == "PURGED" ]]; then
    pass "VG-10 storage delete finished during critical pressure"
  else
    fail "VG-10 storage delete returned ${purged:-missing}"
  fi
  if [[ -n "$bomb_job" ]]; then
    cli job cancel "$bomb_job" --idempotency-key m6-10-bomb-cancel >/dev/null 2>&1 || true
    if wait_job "$bomb_job" CANCELED 45; then
      pass "VG-10 fork bomb cancel finished during critical pressure"
    else
      fail "VG-10 fork bomb cancel stayed $(job_status "$bomb_job")"
    fi
  else
    fail "VG-10 could not submit the fork bomb"
  fi
  stop_burn
  if [[ "$(checksum_file "$storage/resources/$data_id/payload/kept")" == "$data_sum" ]]; then
    pass "VG-10 storage payload checksum is unchanged"
  else
    fail "VG-10 storage payload checksum changed"
  fi
  if [[ "$(checksum_file "$storage/resources/$git_id/payload/.git/objects/$prefix/$rest")" == "$git_sum" ]]; then
    pass "VG-10 git object checksum is unchanged"
  else
    fail "VG-10 git object checksum changed"
  fi
}

gate_vg11() {
  want VG-11 || return 0
  selected=1
  reset_daemon || return 0
  local proj
  proj="$(new_project lab demo m6-11)"
  make_env "$proj" idle m6-11-idle 100 "$small_mem" 16
  cli env start idle --project "$proj" --idempotency-key m6-11-idle-start >/dev/null || true
  if ! wait_observed idle "$proj" RUNNING; then
    fail "VG-11 idle environment did not reach RUNNING"
    return 0
  fi
  local idle_id charged sent
  idle_id="$(env_id idle "$proj")"
  charged="$(sql "SELECT memory_bytes FROM runtime_allocations WHERE environment_id = '$idle_id' AND state != 'RELEASED'")"
  sent="$(sql "SELECT memory_bytes FROM admission_requests WHERE environment_id = '$idle_id' ORDER BY enqueue_seq DESC LIMIT 1")"
  if [[ "$charged" == "$small_mem" ]]; then
    pass "VG-11 an idle environment keeps its reserved memory"
  else
    fail "VG-11 idle charge ${charged:-missing}"
  fi
  if [[ "$sent" == "$small_mem" ]]; then
    pass "VG-11 the stored request quantity matches the caller"
  else
    fail "VG-11 stored quantity ${sent:-missing}"
  fi
  cli env delete idle --project "$proj" --idempotency-key m6-11-idle-del >/dev/null || true
  wait_released "$idle_id" || true

  make_env "$proj" one m6-11-one 100 "$two_gb" 32
  make_env "$proj" two m6-11-two 100 "$two_gb" 32
  make_env "$proj" three m6-11-three 100 "$two_gb" 32
  cli env start one --project "$proj" --idempotency-key m6-11-one-start >/dev/null || true
  cli env start two --project "$proj" --idempotency-key m6-11-two-start >/dev/null || true
  cli env start three --project "$proj" --idempotency-key m6-11-three-start >/dev/null || true
  if wait_admission three "$proj" WAITING_CAPACITY; then
    pass "VG-11 the third 2 GiB environment waits"
  else
    fail "VG-11 third environment class is $(admission_of three "$proj")"
  fi
  if [[ "$(sql "SELECT COUNT(*) FROM runtime_allocations WHERE state != 'RELEASED' AND memory_bytes = $two_gb")" == "2" ]]; then
    pass "VG-11 two 2 GiB allocations are charged"
  else
    fail "VG-11 charged 2 GiB allocations: $(sql "SELECT COUNT(*) FROM runtime_allocations WHERE state != 'RELEASED' AND memory_bytes = $two_gb")"
  fi
  if ! wait_observed one "$proj" RUNNING || ! wait_observed two "$proj" RUNNING; then
    fail "VG-11 admitted environments did not reach RUNNING ($(observed one "$proj") $(observed two "$proj"))"
    return 0
  fi
  # Cancel the waiter before the charged environments release. Otherwise the
  # scheduler admits it, and a reservation with no container stays charged.
  cli env delete three --project "$proj" --idempotency-key m6-11-del-three >/dev/null || true
  local name gone
  for name in one two; do
    gone="$(env_id "$name" "$proj")"
    cli env delete "$name" --project "$proj" --idempotency-key "m6-11-del-$name" >/dev/null || true
    if [[ -n "$gone" ]] && ! wait_released "$gone"; then
      fail "VG-11 $name stayed charged ($(sql "SELECT state || ' ' || memory_bytes FROM runtime_allocations WHERE environment_id = '$gone'"))"
      return 0
    fi
  done

  local three_gb=3221225472
  make_env "$proj" left m6-11-left 100 "$three_gb" 16
  make_env "$proj" right m6-11-right 100 "$three_gb" 16
  cli env start left --project "$proj" --idempotency-key m6-11-left-start >/dev/null 2>&1 &
  local left_pid=$!
  cli env start right --project "$proj" --idempotency-key m6-11-right-start >/dev/null 2>&1 &
  local right_pid=$!
  wait "$left_pid" || true
  wait "$right_pid" || true
  local active="" waiting=""
  for _ in $(seq 1 60); do
    active="$(sql "SELECT COUNT(*) FROM runtime_allocations WHERE state != 'RELEASED' AND memory_bytes = $three_gb")"
    if [[ "$(admission_of left "$proj")" == "WAITING_CAPACITY" || "$(admission_of right "$proj")" == "WAITING_CAPACITY" ]]; then
      waiting=1
    fi
    [[ "$active" == "1" && "$waiting" == 1 ]] && break
    sleep 1
  done
  if [[ "$active" == "1" ]]; then
    pass "VG-11 one of two last-unit starts is charged"
  else
    fail "VG-11 last-unit charges ${active:-0}"
  fi
  if [[ "$waiting" == 1 ]]; then
    pass "VG-11 the other last-unit start waits"
  else
    fail "VG-11 last-unit classes $(admission_of left "$proj") $(admission_of right "$proj")"
  fi
  local admitted_running=0
  for _ in $(seq 1 90); do
    if [[ "$(observed left "$proj")" == "RUNNING" || "$(observed right "$proj")" == "RUNNING" ]]; then
      admitted_running=1
      break
    fi
    sleep 1
  done
  if [[ "$admitted_running" != 1 ]]; then
    fail "VG-11 the charged last-unit environment did not reach RUNNING ($(observed left "$proj") $(admission_of left "$proj") $(observed right "$proj") $(admission_of right "$proj") charges $(sql "SELECT COALESCE(SUM(memory_bytes),0) FROM runtime_allocations WHERE state != 'RELEASED'"))"
    return 0
  fi
  local waiting_name=""
  for name in left right; do
    if [[ "$(admission_of "$name" "$proj")" == "WAITING_CAPACITY" ]]; then
      waiting_name="$name"
      cli env delete "$name" --project "$proj" --idempotency-key "m6-11-del-$name" >/dev/null || true
    fi
  done
  for name in left right; do
    [[ "$name" == "$waiting_name" ]] && continue
    gone="$(env_id "$name" "$proj")"
    cli env delete "$name" --project "$proj" --idempotency-key "m6-11-del-$name-run" >/dev/null || true
    if [[ -n "$gone" ]] && ! wait_released "$gone"; then
      fail "VG-11 $name stayed charged ($(sql "SELECT state || ' ' || memory_bytes FROM runtime_allocations WHERE environment_id = '$gone'"))"
      return 0
    fi
  done

  make_env "$proj" over m6-11-over $((WORKLOAD_CPU_MILLIS + 100)) "$small_mem" 16
  cli env start over --project "$proj" --idempotency-key m6-11-over-start >/dev/null || true
  if wait_admission over "$proj" UNSCHEDULABLE; then
    pass "VG-11 a cpu request above the 1/1 pool is unschedulable"
  else
    fail "VG-11 oversize cpu class is $(admission_of over "$proj")"
  fi
  # The oversized request stays the head of its project. A second project is the
  # one whose 800 + 800 millis sum is compared with the empty 1/1 pool.
  local cpu_proj
  cpu_proj="$(new_project lab cpu m6-11-cpu)"
  make_env "$cpu_proj" cpu1 m6-11-cpu1 800 "$small_mem" 16
  make_env "$cpu_proj" cpu2 m6-11-cpu2 800 "$small_mem" 16
  cli env start cpu1 --project "$cpu_proj" --idempotency-key m6-11-cpu1-start >/dev/null || true
  if wait_observed cpu1 "$cpu_proj" RUNNING; then
    cli env start cpu2 --project "$cpu_proj" --idempotency-key m6-11-cpu2-start >/dev/null || true
    if wait_admission cpu2 "$cpu_proj" WAITING_CAPACITY; then
      pass "VG-11 a cpu sum above the 1/1 pool is not admitted"
    else
      fail "VG-11 second cpu class is $(admission_of cpu2 "$cpu_proj")"
    fi
  else
    fail "VG-11 first cpu environment did not reach RUNNING ($(observed cpu1 "$cpu_proj") $(admission_of cpu1 "$cpu_proj"))"
  fi
}

runtime_point() {
  local point="$1" phrase="$2" key="$3" want_state="$4" want_containers="$5"
  reset_daemon "AIC_FAILPOINT=$point" || return 0
  local proj
  proj="$(new_project lab fp "$key")"
  make_env "$proj" crash "$key" 100 "$small_mem" 16
  cli env start crash --project "$proj" --idempotency-key "$key-start" >/dev/null 2>&1 || true
  local id state containers
  id=""
  for _ in $(seq 1 30); do
    id="$(env_id crash "$proj")"
    state="$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id'")"
    containers="$(workload_ids "$id" | wc -l | tr -d ' ')"
    [[ "$state" == "$want_state" && "$containers" == "$want_containers" ]] && break
    sleep 1
  done
  if [[ "$state" != "$want_state" || "$containers" != "$want_containers" ]]; then
    fail "VG-12 $point before restart state ${state:-missing} containers ${containers:-missing}"
    return 0
  fi
  stop_daemon
  if ! start_daemon; then
    fail "VG-12 $point restart did not listen"
    return 0
  fi
  local after=""
  for _ in $(seq 1 60); do
    after="$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id'")"
    [[ "$after" == "ACTIVE" || "$after" == "RELEASED" ]] && break
    sleep 1
  done
  containers="$(workload_ids "$id" | wc -l | tr -d ' ')"
  local rows
  rows="$(sql "SELECT COUNT(*) FROM runtime_allocations WHERE environment_id = '$id'")"
  if [[ "$rows" == "1" && "$containers" -le 1 && ( "$after" == "ACTIVE" || "$after" == "RELEASED" ) ]]; then
    pass "$phrase"
  else
    fail "VG-12 $point after restart rows ${rows:-0} state ${after:-missing} containers ${containers:-missing}"
  fi
}

release_point() {
  local point="$1" phrase="$2" key="$3" want_present="$4"
  reset_daemon || return 0
  local proj
  proj="$(new_project lab rel "$key")"
  make_env "$proj" gone "$key" 100 "$small_mem" 16
  cli env start gone --project "$proj" --idempotency-key "$key-start" >/dev/null || true
  if ! wait_observed gone "$proj" RUNNING; then
    fail "VG-12 $point environment did not reach RUNNING"
    return 0
  fi
  local id
  id="$(env_id gone "$proj")"
  stop_daemon
  if ! start_daemon "AIC_FAILPOINT=$point"; then
    fail "VG-12 $point failpoint daemon did not listen"
    return 0
  fi
  cli env delete gone --project "$proj" --idempotency-key "$key-del" >/dev/null 2>&1 || true
  local state="" containers=""
  for _ in $(seq 1 90); do
    state="$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id' AND state != 'RELEASED' LIMIT 1")"
    containers="$(workload_ids "$id" | wc -l | tr -d ' ')"
    if [[ -n "$state" && "$containers" == "$want_present" ]]; then
      break
    fi
    sleep 1
  done
  if [[ -z "$state" || "$containers" != "$want_present" ]]; then
    fail "VG-12 $point held state ${state:-released} containers ${containers:-missing}"
    return 0
  fi
  stop_daemon
  if ! start_daemon; then
    fail "VG-12 $point restart did not listen"
    return 0
  fi
  for _ in $(seq 1 90); do
    [[ "$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id'")" == "RELEASED" ]] && break
    sleep 1
  done
  containers="$(workload_ids "$id" | wc -l | tr -d ' ')"
  if [[ "$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id'")" == "RELEASED" && "$containers" == "0" ]]; then
    pass "$phrase"
  else
    fail "VG-12 $point final state $(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$id'") containers $containers"
  fi
}

gate_vg12() {
  want VG-12 || return 0
  selected=1
  runtime_point after_allocation_commit "VG-12 the allocation crash kept a single charged generation" m6-12a RESERVED 0
  runtime_point after_slice_ensure "VG-12 after_slice_ensure kept a single charged generation" m6-12b PROVISIONING 0
  runtime_point after_cgroup_verify_before_active "VG-12 after_cgroup_verify_before_active kept a single charged generation" m6-12c PROVISIONING 1
  release_point after_release_intent_before_remove "VG-12 after_release_intent_before_remove kept the charge" m6-12d 1
  release_point after_absence_verify_before_released "VG-12 after_absence_verify_before_released reached released from observation" m6-12e 0

  reset_daemon AIC_FAILPOINT=after_quota_set_before_ready || return 0
  local proj row id state
  proj="$(new_project quota quota m6-12q)"
  row="$(storage_create "$proj" 1048576 100 m6-12q)"
  id="$(echo "$row" | awk 'NR==1 {print $1}')"
  if [[ -z "$id" ]]; then
    id="$(sql "SELECT id FROM storage_resources WHERE project_id = '$proj' LIMIT 1")"
  fi
  state=""
  local resource_state=""
  for _ in $(seq 1 20); do
    state="$(sql "SELECT state FROM storage_quota_reservations WHERE resource_id = '$id'")"
    resource_state="$(sql "SELECT state FROM storage_resources WHERE id = '$id'")"
    if [[ -n "$resource_state" && "$resource_state" != "READY" && "$resource_state" != "PURGED" ]]; then
      if [[ -z "$state" || ( "$state" != "ACTIVE" && "$state" != "RELEASED" ) ]]; then
        break
      fi
    fi
    sleep 1
  done
  if [[ -z "$resource_state" || "$resource_state" == "READY" || "$resource_state" == "PURGED" ]]; then
    fail "VG-12 quota failpoint resource ${resource_state:-missing} reservation ${state:-none}"
  else
    stop_daemon
    if start_daemon; then
      local ready=""
      for _ in $(seq 1 30); do
        ready="$(sql "SELECT r.state || ' ' || q.state FROM storage_resources r JOIN storage_quota_reservations q ON q.resource_id = r.id WHERE r.id = '$id'")"
        [[ "$ready" == "READY ACTIVE" ]] && break
        sleep 1
      done
      local count
      count="$(sql "SELECT COUNT(*) FROM storage_quota_reservations WHERE resource_id = '$id'")"
      if [[ "$ready" == "READY ACTIVE" && "$count" == "1" ]]; then
        pass "VG-12 after_quota_set_before_ready kept the storage charge"
      else
        fail "VG-12 quota after restart ${ready:-missing} rows ${count:-0}"
      fi
    else
      fail "VG-12 quota restart did not listen"
    fi
  fi

  reset_daemon || return 0
  proj="$(new_project lab gen m6-12g)"
  make_env "$proj" gen m6-12g 100 "$small_mem" 16
  cli env start gen --project "$proj" --idempotency-key m6-12g-start >/dev/null || true
  if ! wait_observed gen "$proj" RUNNING; then
    fail "VG-12 generation environment did not reach RUNNING"
    return 0
  fi
  local gid
  gid="$(env_id gen "$proj")"
  cli env recreate gen --project "$proj" --image "$image" --cpu-millis 100 --memory-bytes 134217728 --pids 16 --idempotency-key m6-12g-recreate >/dev/null 2>&1 || true
  local new_state=""
  for _ in $(seq 1 90); do
    new_state="$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$gid' AND memory_bytes = 134217728")"
    [[ -n "$new_state" && "$(sql "SELECT state FROM runtime_allocations WHERE environment_id = '$gid' AND memory_bytes = $small_mem")" == "RELEASED" ]] && break
    sleep 1
  done
  if [[ "$new_state" != "" && "$new_state" != "RELEASED" && "$(sql "SELECT memory_bytes FROM runtime_allocations WHERE environment_id = '$gid' AND memory_bytes = 134217728")" == "134217728" ]]; then
    pass "VG-12 an older generation release left the newer charge"
  else
    fail "VG-12 newer generation state ${new_state:-missing}"
  fi
}

gate_vg13() {
  want VG-13 || return 0
  selected=1
  reset_daemon || return 0
  local ws light heavy anchor
  ws="$(cli workspace create lab --idempotency-key m6-13-ws | awk '{print $1}')"
  light="$(cli project create light --workspace "$ws" --idempotency-key m6-13-light | awk '{print $1}')"
  heavy="$(cli project create heavy --workspace "$ws" --idempotency-key m6-13-heavy | awk '{print $1}')"
  anchor="$(cli project create anchor --workspace "$ws" --idempotency-key m6-13-anchor | awk '{print $1}')"
  cli project budget "$light" --weight 1 >/dev/null
  cli project budget "$heavy" --weight 2 >/dev/null
  local large=3221225472
  make_env "$light" base m6-13-lb 50 "$small_mem" 16
  make_env "$heavy" base m6-13-hb 50 "$small_mem" 16
  make_env "$anchor" hold m6-13-hold 50 "$two_gb" 16
  make_env "$light" wait m6-13-wait 50 "$large" 16
  make_env "$heavy" next m6-13-next 50 "$large" 16
  cli env start base --project "$light" --idempotency-key m6-13-lb-start >/dev/null || true
  cli env start base --project "$heavy" --idempotency-key m6-13-hb-start >/dev/null || true
  cli env start hold --project "$anchor" --idempotency-key m6-13-hold-start >/dev/null || true
  if wait_observed hold "$anchor" RUNNING && wait_observed base "$light" RUNNING && wait_observed base "$heavy" RUNNING; then
    cli env start wait --project "$light" --idempotency-key m6-13-wait-start >/dev/null || true
    cli env start next --project "$heavy" --idempotency-key m6-13-next-start >/dev/null || true
    cli env delete hold --project "$anchor" --idempotency-key m6-13-hold-del >/dev/null || true
    if wait_admission next "$heavy" ADMITTED && wait_admission wait "$light" WAITING_CAPACITY; then
      pass "VG-13 weight 2 is admitted before the earlier weight 1 head"
    else
      fail "VG-13 classes light=$(admission_of wait "$light") heavy=$(admission_of next "$heavy")"
    fi
  else
    fail "VG-13 the equal-charge environments did not reach RUNNING"
  fi

  reset_daemon || return 0
  ws="$(cli workspace create lab --idempotency-key m6-13z-ws | awk '{print $1}')"
  light="$(cli project create early --workspace "$ws" --idempotency-key m6-13z-light | awk '{print $1}')"
  heavy="$(cli project create late --workspace "$ws" --idempotency-key m6-13z-heavy | awk '{print $1}')"
  anchor="$(cli project create hold --workspace "$ws" --idempotency-key m6-13z-anchor | awk '{print $1}')"
  cli project budget "$light" --weight 1 >/dev/null
  cli project budget "$heavy" --weight 2 >/dev/null
  make_env "$anchor" hold m6-13z-hold 50 "$large" 16
  make_env "$light" first m6-13z-first 50 "$two_gb" 16
  make_env "$heavy" second m6-13z-second 50 "$two_gb" 16
  cli env start hold --project "$anchor" --idempotency-key m6-13z-hold-start >/dev/null || true
  if wait_observed hold "$anchor" RUNNING; then
    cli env start first --project "$light" --idempotency-key m6-13z-first-start >/dev/null || true
    cli env start second --project "$heavy" --idempotency-key m6-13z-second-start >/dev/null || true
    wait_admission first "$light" WAITING_CAPACITY || true
    wait_admission second "$heavy" WAITING_CAPACITY || true
    cli env delete hold --project "$anchor" --idempotency-key m6-13z-hold-del >/dev/null || true
    local first_id admitted=""
    first_id="$(env_id first "$light")"
    for _ in $(seq 1 40); do
      admitted="$(sql "SELECT project_id FROM runtime_allocations WHERE state != 'RELEASED' AND memory_bytes = $two_gb ORDER BY created_at LIMIT 1")"
      [[ "$admitted" == "$light" ]] && break
      sleep 0.5
    done
    if [[ "$admitted" == "$light" ]]; then
      pass "VG-13 zero charge admits the earlier head"
    else
      fail "VG-13 zero-charge first project ${admitted:-missing} want $light"
    fi
  else
    fail "VG-13 zero-charge hold did not reach RUNNING"
  fi

  reset_daemon || return 0
  ws="$(cli workspace create lab --idempotency-key m6-13r-ws | awk '{print $1}')"
  light="$(cli project create a --workspace "$ws" --idempotency-key m6-13r-a | awk '{print $1}')"
  heavy="$(cli project create b --workspace "$ws" --idempotency-key m6-13r-b | awk '{print $1}')"
  anchor="$(cli project create c --workspace "$ws" --idempotency-key m6-13r-c | awk '{print $1}')"
  make_env "$anchor" hold m6-13r-hold 50 "$large" 16
  make_env "$light" wait m6-13r-wait 50 "$two_gb" 16
  make_env "$heavy" next m6-13r-next 50 "$two_gb" 16
  cli env start hold --project "$anchor" --idempotency-key m6-13r-hold-start >/dev/null || true
  if ! wait_observed hold "$anchor" RUNNING; then
    fail "VG-13 restart hold did not reach RUNNING"
  else
    cli env start wait --project "$light" --idempotency-key m6-13r-wait-start >/dev/null || true
    cli env start next --project "$heavy" --idempotency-key m6-13r-next-start >/dev/null || true
    wait_admission wait "$light" WAITING_CAPACITY || true
    local head_before charge_before head_after charge_after
    head_before="$(sql "SELECT environment_id FROM admission_requests WHERE class IN ('QUEUED','WAITING_CAPACITY','WAITING_PRESSURE','WAITING_DEPENDENCY') ORDER BY enqueue_seq LIMIT 1")"
    charge_before="$(sql "SELECT COALESCE(SUM(memory_bytes),0) FROM runtime_allocations WHERE state != 'RELEASED'")"
    stop_daemon
    if start_daemon; then
      sleep 2
      head_after="$(sql "SELECT environment_id FROM admission_requests WHERE class IN ('QUEUED','WAITING_CAPACITY','WAITING_PRESSURE','WAITING_DEPENDENCY') ORDER BY enqueue_seq LIMIT 1")"
      charge_after="$(sql "SELECT COALESCE(SUM(memory_bytes),0) FROM runtime_allocations WHERE state != 'RELEASED'")"
      if [[ -n "$head_before" && "$head_before" == "$head_after" && "$charge_before" == "$charge_after" ]]; then
        pass "VG-13 restart preserved the waiting head and the charge"
      else
        fail "VG-13 restart head $head_before->$head_after charge $charge_before->$charge_after"
      fi
    else
      fail "VG-13 restart did not listen"
    fi
  fi

  reset_daemon || return 0
  ws="$(cli workspace create lab --idempotency-key m6-13h-ws | awk '{print $1}')"
  light="$(cli project create big --workspace "$ws" --idempotency-key m6-13h-big | awk '{print $1}')"
  heavy="$(cli project create small --workspace "$ws" --idempotency-key m6-13h-small | awk '{print $1}')"
  anchor="$(cli project create anchor --workspace "$ws" --idempotency-key m6-13h-anchor | awk '{print $1}')"
  make_env "$anchor" hold m6-13h-hold 50 "$two_gb" 16
  make_env "$light" wait m6-13h-wait 50 "$large" 16
  make_env "$heavy" next m6-13h-next 50 "$small_mem" 16
  cli env start hold --project "$anchor" --idempotency-key m6-13h-hold-start >/dev/null || true
  if wait_observed hold "$anchor" RUNNING; then
    cli env start wait --project "$light" --idempotency-key m6-13h-wait-start >/dev/null || true
    if wait_admission wait "$light" WAITING_CAPACITY; then
      cli env start next --project "$heavy" --idempotency-key m6-13h-next-start >/dev/null || true
      if wait_admission next "$heavy" ADMITTED && wait_admission wait "$light" WAITING_CAPACITY; then
        pass "VG-13 a head that does not fit stays the head"
        pass "VG-13 the large request is still waiting"
      else
        fail "VG-13 blocked head big=$(admission_of wait "$light") small=$(admission_of next "$heavy")"
      fi
    else
      fail "VG-13 large request class is $(admission_of wait "$light")"
    fi
  else
    fail "VG-13 blocked-head anchor did not reach RUNNING"
  fi
}

gate_vg14() {
  want VG-14 || return 0
  selected=1
  reset_daemon || return 0
  local proj
  proj="$(new_project lab press m6-14)"
  make_env "$proj" kept m6-14-kept 100 "$small_mem" 16
  make_env "$proj" brief m6-14-brief 100 "$small_mem" 16
  cli env start kept --project "$proj" --idempotency-key m6-14-kept-start >/dev/null || true
  if ! wait_observed kept "$proj" RUNNING; then
    fail "VG-14 kept environment did not reach RUNNING"
    return 0
  fi
  local sleep_job extra extra_id extra_gen
  sleep_job="$(cli job run --project "$proj" --env kept --log-max-bytes 4096 --idempotency-key m6-14-sleep -- sleep 300 || true)"
  extra="$(storage_create "$proj" 1048576 100 m6-14-extra)"
  extra_id="$(echo "$extra" | awk 'NR==1 {print $1}')"
  extra_gen="$(echo "$extra" | awk 'NR==1 {print $4}')"
  start_burn 3 3 1
  sleep 3
  stop_burn
  cli env start brief --project "$proj" --idempotency-key m6-14-brief-start >/dev/null || true
  if wait_observed brief "$proj" RUNNING 45; then
    pass "VG-14 a short burn does not pause a start"
  else
    fail "VG-14 short burn left class $(admission_of brief "$proj")"
  fi

  local duty=0.25 found="" avg
  local attempt
  for attempt in 1 2 3 4; do
    start_burn 50 4 "$duty"
    local hot=0 warm=0
    for _ in $(seq 1 12); do
      sleep 1
      avg="$(cpu_avg10)"
      if [[ "$avg" -ge 50 ]]; then
        hot=1
        break
      fi
      if [[ "$avg" -ge 20 ]]; then
        warm=1
      fi
    done
    if [[ "$hot" == 1 ]]; then
      stop_burn
      duty="$(python3 -c "print(max(0.05, $duty * 0.6))")"
      sleep 3
      continue
    fi
    if [[ "$warm" == 1 ]]; then
      sleep 12
      avg="$(cpu_avg10)"
      if [[ "$avg" -ge 20 && "$avg" -lt 50 ]]; then
        found=1
        break
      fi
    fi
    stop_burn
    duty="$(python3 -c "print(min(0.95, $duty + 0.2))")"
  done
  if [[ "$found" == 1 ]]; then
    if [[ -n "$sleep_job" ]]; then
      cli job cancel "$sleep_job" --idempotency-key m6-14-press-cancel >/dev/null 2>&1 || true
    fi
    local purged
    purged="$(cli storage delete "$extra_id" --project "$proj" --generation "$extra_gen" --idempotency-key m6-14-press-del 2>/dev/null || true)"
    if [[ "$(echo "$purged" | awk '{print $3}')" == "PURGED" ]] && { [[ -z "$sleep_job" ]] || wait_job "$sleep_job" CANCELED 45; }; then
      pass "VG-14 cleanup finished during pressured"
    else
      fail "VG-14 pressured cleanup delete ${purged:-missing} cancel $(job_status "$sleep_job")"
    fi
  else
    fail "VG-14 could not hold CPU pressure between the low and high fixtures"
  fi
  stop_burn

  extra="$(storage_create "$proj" 1048576 100 m6-14-extra2)"
  extra_id="$(echo "$extra" | awk 'NR==1 {print $1}')"
  extra_gen="$(echo "$extra" | awk 'NR==1 {print $4}')"
  sleep_job="$(cli job run --project "$proj" --env kept --log-max-bytes 4096 --idempotency-key m6-14-sleep2 -- sleep 90 || true)"
  sleep 1
  local recover_proj=""
  if ! hold_critical; then
    fail "VG-14 cpu pressure stayed below the fixture; $(head -n 1 /proc/pressure/cpu 2>/dev/null || echo 'no pressure file')"
  else
    make_env "$proj" press m6-14-press 100 "$small_mem" 16
    cli env start press --project "$proj" --idempotency-key m6-14-crit-start >/dev/null || true
    if wait_admission press "$proj" WAITING_PRESSURE; then
      pass "VG-14 sustained CPU pressure pauses a start"
    else
      fail "VG-14 start class is $(admission_of press "$proj")"
    fi
    local rejected purged
    rejected="$(cli job run --project "$proj" --env kept --log-max-bytes 4096 --idempotency-key m6-14-reject -- true || true)"
    if [[ -n "$sleep_job" ]]; then
      cli job cancel "$sleep_job" --idempotency-key m6-14-crit-cancel >/dev/null 2>&1 || true
    fi
    purged="$(cli storage delete "$extra_id" --project "$proj" --generation "$extra_gen" --idempotency-key m6-14-crit-del 2>/dev/null || true)"
    # Stop the burn and issue the recovery start before waiting out cancellation.
    # The 30s recovery would otherwise elapse during that wait.
    stop_burn
    # A second request on the pressured project stays behind that head and keeps
    # its initial class. This start is the head of its own project.
    recover_proj="$(new_project lab recover m6-14r)"
    make_env "$recover_proj" early m6-14-early 100 "$small_mem" 16
    cli env start early --project "$recover_proj" --idempotency-key m6-14-early-start >/dev/null || true
    if wait_admission early "$recover_proj" WAITING_PRESSURE 15; then
      pass "VG-14 a start during recovery still waits"
    else
      fail "VG-14 early recovery class is $(admission_of early "$recover_proj") avg $(cpu_avg10)"
    fi
    if [[ -z "$rejected" && "$(echo "$purged" | awk '{print $3}')" == "PURGED" ]] && { [[ -z "$sleep_job" ]] || wait_job "$sleep_job" CANCELED 45; }; then
      pass "VG-14 cleanup finished during critical"
    else
      fail "VG-14 critical cleanup reject ${rejected:-empty} delete ${purged:-missing}"
    fi
  fi
  stop_burn
  local quiet=""
  for _ in $(seq 1 40); do
    if [[ "$(cpu_avg10)" -lt 20 ]]; then
      quiet=1
      break
    fi
    sleep 1
  done
  if [[ -n "$quiet" ]]; then
    sleep 35
  fi
  if [[ -n "$recover_proj" ]]; then
    make_env "$recover_proj" late m6-14-late 100 "$small_mem" 16
    cli env start late --project "$recover_proj" --idempotency-key m6-14-late-start >/dev/null || true
    if wait_observed late "$recover_proj" RUNNING 60; then
      pass "VG-14 a start after recovery is admitted"
    else
      fail "VG-14 late recovery class is $(admission_of late "$recover_proj") avg $(cpu_avg10)"
    fi
  fi

  reset_daemon || return 0
  proj="$(new_project lab shrink m6-14s)"
  make_env "$proj" kept m6-14s-kept 100 "$small_mem" 16
  cli env start kept --project "$proj" --idempotency-key m6-14s-start >/dev/null || true
  if ! wait_observed kept "$proj" RUNNING; then
    fail "VG-14 charged environment did not reach RUNNING"
    return 0
  fi
  local charged
  charged="$(sql "SELECT memory_bytes FROM runtime_allocations WHERE state != 'RELEASED' ORDER BY created_at DESC LIMIT 1")"
  stop_daemon
  if [[ -z "$charged" ]]; then
    fail "VG-14 there was no charged allocation to shrink under"
    return 0
  fi
  local replaced=() take_next="" arg
  for arg in "${AIC_POOL_ARGS[@]}"; do
    if [[ "$take_next" == "1" ]]; then
      replaced+=("$((charged / 2))")
      take_next=""
      continue
    fi
    replaced+=("$arg")
    if [[ "$arg" == "--workload-memory-bytes" ]]; then
      take_next=1
    fi
  done
  AIC_POOL_ARGS=("${replaced[@]}")
  if ! start_daemon; then
    fail "VG-14 shrunk daemon did not listen"
    return 0
  fi
  local over same
  over="$(sql 'SELECT overallocated FROM host_policy ORDER BY generation DESC LIMIT 1')"
  if [[ "$over" == "1" ]]; then
    pass "VG-14 a shrunk pool is marked overallocated"
  else
    fail "VG-14 overallocated flag is ${over:-missing}"
  fi
  same="$(sql "SELECT memory_bytes FROM runtime_allocations WHERE state != 'RELEASED' ORDER BY created_at DESC LIMIT 1")"
  if [[ "$same" == "$charged" ]]; then
    pass "VG-14 shrinking the pool left the charge unchanged"
  else
    fail "VG-14 charge changed from $charged to ${same:-missing}"
  fi
  make_env "$proj" more m6-14s-more 100 "$charged" 16
  cli env start more --project "$proj" --idempotency-key m6-14s-more-start >/dev/null || true
  local more_class more_charge
  more_class="$(admission_of more "$proj")"
  for _ in $(seq 1 20); do
    more_class="$(admission_of more "$proj")"
    [[ "$more_class" == "UNSCHEDULABLE" || "$more_class" == "WAITING_CAPACITY" ]] && break
    sleep 1
  done
  more_charge="$(sql "SELECT COALESCE(SUM(memory_bytes),0) FROM runtime_allocations WHERE state != 'RELEASED'")"
  if [[ "$more_class" == "UNSCHEDULABLE" || "$more_class" == "WAITING_CAPACITY" ]] && [[ "$more_charge" == "$charged" ]]; then
    pass "VG-14 an increase is rejected while the pool is overallocated"
  else
    fail "VG-14 increase class ${more_class:-missing} charge $more_charge"
  fi
}

gate_vg07
gate_vg08
gate_vg09
gate_vg10
gate_vg11
gate_vg12
gate_vg13
gate_vg14

if [[ "$selected" == 0 ]]; then
  fail "no gate selected from GATES=${GATES:-all}"
fi
echo "failures=$fails"
echo "uncovered: container writable layer, docker images, container logs, temporary files and staging, platform metadata on a shared filesystem"
exit $((fails > 0))
