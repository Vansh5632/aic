#!/usr/bin/env bash
# M5a checks that need a real environment. Binaries and migrations/ sit next to this script.
# The host-only gates in gates.sh stay separate. This script runs on the lab VM.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"
aicd="${M5_AICD:-$dir/aicd}"
aic="${M5_AIC:-$dir/aic}"
launcher="${M5_LAUNCHER:-$dir/aic-launcher}"
sidecar="${M5_SIDECAR:-$dir/aic-sidecar}"
migrations="${M5_MIGRATIONS:-$dir/migrations}"
image="${M5_RUNTIME_IMAGE:-alpine:latest}"
sidecar_image="${M5_SIDECAR_IMAGE:-debian:bookworm-slim}"
fails=0
pid=""
failpoint=""
socket=""
db=""
storage=""
import=""
proj=""
port=7461

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

stop_daemon() {
  if [[ -n "${pid:-}" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

remove_containers() {
  if [[ -n "${db:-}" && -f "$db" ]]; then
    ids="$(python3 - "$db" <<'PY' 2>/dev/null || true
import sqlite3, sys
print(" ".join(row[0] for row in sqlite3.connect(sys.argv[1]).execute("select id from environments")))
PY
)"
    for id in $ids; do
      docker ps -aq --filter "label=aic.environment_id=$id" | xargs -r docker rm -f >/dev/null 2>&1 || true
    done
  fi
}
trap 'stop_daemon; remove_containers' EXIT

start_daemon() {
  stop_daemon
  if [[ -n "${failpoint:-}" ]]; then
    AIC_FAILPOINT="$failpoint" "$aicd" \
      --socket "$socket" --db "$db" --migrations "$migrations" \
      --launcher "$launcher" \
      --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 \
      --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port "$port" --ca-dir "$ca" \
      --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" \
      >/tmp/aic-m5-runtime.log 2>&1 &
  else
    "$aicd" \
      --socket "$socket" --db "$db" --migrations "$migrations" \
      --launcher "$launcher" \
      --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 \
      --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port "$port" --ca-dir "$ca" \
      --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" \
      >/tmp/aic-m5-runtime.log 2>&1 &
  fi
  pid="$!"
  for _ in $(seq 1 50); do
    if [[ -S "$socket" ]]; then
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

# crash_at_failpoint waits until the convergence loop stops at the failpoint,
# then kills aicd with SIGKILL, so no later step or shutdown code runs.
crash_at_failpoint() {
  for _ in $(seq 1 80); do
    if grep -q 'converge: .*failpoint' /tmp/aic-m5-runtime.log; then
      kill -9 "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
      pid=""
      rm -f "$socket"
      return 0
    fi
    sleep 0.25
  done
  return 1
}

cli() { "$aic" --socket "$socket" "$@"; }

observed() {
  # env status hides a deleted environment, so the row is the evidence for ABSENT.
  python3 - "$db" "$proj" "$1" <<'PY'
import sqlite3, sys
row = sqlite3.connect(sys.argv[1]).execute(
    "select observed_state from environments where project_id=? and name=? order by rowid desc limit 1", sys.argv[2:4]).fetchone()
print(row[0] if row else "")
PY
}

wait_observed() {
  local name="$1" want="$2"
  for _ in $(seq 1 120); do
    if [[ "$(observed "$name")" == "$want" ]]; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

job_status() { cli job get "$1" 2>/dev/null | awk '{print $2}'; }

wait_job() {
  local id="$1" want="$2" status=""
  for _ in $(seq 1 60); do
    status="$(job_status "$id")"
    if [[ "$status" == "$want" ]]; then
      return 0
    fi
    sleep 0.5
  done
  echo "job $id stayed ${status:-unknown}" >&2
  return 1
}

# The payload belongs to the project uid, so git needs the exception to run as root.
host_git() { git -c safe.directory='*' -C "$payload" "$@"; }

resource_count() {
  python3 - "$db" <<'PY'
import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute("select count(*) from storage_resources").fetchone()[0])
PY
}

workload_count() {
  docker ps -aq --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload" | awk 'END {print NR+0}'
}

configure() {
  local name="$1" key="$2"
  cli env config "$name" --project "$proj" --image "$image" \
    --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key "$key" >/dev/null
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

tmp="$(mktemp -d)"
socket="$tmp/aic.sock"
db="$tmp/aic.db"
storage="$tmp/storage"
import="$tmp/import"
ca="$tmp/ca"
mkdir -m 0700 "$storage" "$import" "$ca"
if ! start_daemon; then
  fail "aicd did not listen"
  echo "failures=$fails"
  exit 1
fi
pass "aicd started for the runtime gates"

ws="$(cli workspace create lab --idempotency-key m5r-ws | awk '{print $1}')"
proj="$(cli project create demo --workspace "$ws" --idempotency-key m5r-proj | awk '{print $1}')"
env_a="$(cli env create a --project "$proj" --idempotency-key m5r-env-a | awk '{print $1}')"
env_b="$(cli env create b --project "$proj" --idempotency-key m5r-env-b | awk '{print $1}')"
data="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5r-matrix)"
data_id="$(echo "$data" | awk '{print $1}')"
data_gen="$(echo "$data" | awk '{print $4}')"
if ! cli env bind "$env_a" --project "$proj" --resource "$data_id" --target /data --mode EXCLUSIVE_RW --generation "$data_gen" --idempotency-key m5r-matrix-a >/dev/null; then
  fail "first exclusive bind was rejected"
else
  pass "first exclusive bind was accepted"
fi
if cli env bind "$env_b" --project "$proj" --resource "$data_id" --target /data --mode EXCLUSIVE_RW --generation "$data_gen" --idempotency-key m5r-matrix-b >/tmp/aic-m5-runtime-bind.err 2>&1; then
  fail "second exclusive bind was accepted"
else
  pass "second exclusive bind was rejected"
fi
if cli env bind "$env_b" --project "$proj" --resource "$data_id" --target /data --mode READ_ONLY --generation "$data_gen" --idempotency-key m5r-matrix-ro >/tmp/aic-m5-runtime-ro.err 2>&1; then
  fail "read-only bind was accepted beside a writer"
else
  pass "read-only bind was rejected beside a writer"
fi

repo="$import/origin"
mkdir -p "$repo"
git -C "$repo" init -q
git -C "$repo" config user.email aic@example.com
git -C "$repo" config user.name aic
echo base > "$repo/base.txt"
git -C "$repo" add base.txt
git -C "$repo" commit -q -m base
git daemon --reuseaddr --export-all --base-path="$import" --port=19419 --listen="$lab_git_host" "$import" >/tmp/aic-m5-runtime-git.log 2>&1 &
git_pid="$!"
sleep 0.3
cloned="$(cli storage create --project "$proj" --kind SOURCE_TREE --git "git://$lab_git_host:19419/origin" --bytes 67108864 --inodes 10000 --idempotency-key m5r-clone 2>/tmp/aic-m5-runtime-clone.err || true)"
kill "$git_pid" 2>/dev/null || true
wait "$git_pid" 2>/dev/null || true
clone_id="$(echo "$cloned" | awk '{print $1}')"
clone_gen="$(echo "$cloned" | awk '{print $4}')"
clone_state="$(echo "$cloned" | awk '{print $3}')"
if [[ "$clone_state" != "READY" || ! -d "$storage/resources/$clone_id/payload/.git" ]]; then
  fail "anonymous clone did not become READY"
else
  pass "anonymous clone is READY"
fi

web="$(cli env create web --project "$proj" --idempotency-key m5r-web | awk '{print $1}')"
if [[ -n "$clone_id" ]] && cli env bind "$web" --project "$proj" --resource "$clone_id" --target /src --mode EXCLUSIVE_RW --generation "$clone_gen" --idempotency-key m5r-web-bind >/dev/null \
  && configure web m5r-web-config && cli env start web --project "$proj" --idempotency-key m5r-web-start >/dev/null \
  && wait_observed web RUNNING; then
  pass "clone environment reached RUNNING"
else
  fail "clone environment did not reach RUNNING"
  cli env status web --project "$proj" || true
fi
write_job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m5r-write -- sh -c 'echo local > /src/local.txt; echo dirty > /src/dirty.txt' | awk 'NR==1 {print $1}')"
if [[ -n "$write_job" ]] && wait_job "$write_job" SUCCEEDED; then
  pass "job wrote the clone files"
else
  fail "job did not write the clone files"
fi
payload="$storage/resources/$clone_id/payload"
committed=0
if docker run --rm --network none "$image" git --version >/dev/null 2>&1; then
  commit_job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m5r-commit -- sh -c 'git -C /src add local.txt && git -C /src -c user.email=aic@example.com -c user.name=aic commit -m local' | awk 'NR==1 {print $1}')"
  if [[ -n "$commit_job" ]] && wait_job "$commit_job" SUCCEEDED; then
    committed=1
  fi
elif host_git add local.txt && host_git -c user.email=aic@example.com -c user.name=aic commit -q -m local; then
  committed=1
fi
if [[ "$committed" == 1 ]]; then
  pass "local commit was recorded in the clone"
else
  fail "local commit was not recorded"
fi
if cli env stop web --project "$proj" --idempotency-key m5r-web-stop >/dev/null && wait_observed web STOPPED; then
  pass "clone environment stopped"
else
  fail "clone environment did not stop"
fi
if cli env recreate web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m5r-web-recreate >/dev/null \
  && wait_observed web RUNNING; then
  again="$(cli env status web --project "$proj" | awk 'NR==1 {print $1}')"
  if [[ "$again" == "$web" ]]; then
    pass "recreate kept the environment id"
  else
    fail "recreate changed the environment id to $again"
  fi
else
  fail "recreate did not reach RUNNING"
fi
if [[ -f "$payload/dirty.txt" && -f "$payload/local.txt" ]] && host_git log --oneline | grep -q local \
  && host_git status --porcelain | grep -q dirty.txt; then
  pass "uncommitted file and local commit survived recreate"
else
  fail "clone contents did not survive recreate"
fi
before="$(resource_count)"
if cli env delete web --project "$proj" --idempotency-key m5r-web-delete >/dev/null && wait_observed web ABSENT; then
  state="$(cli storage get "$clone_id" | awk '{print $3}')"
  if [[ "$state" == "READY" && -f "$payload/dirty.txt" && "$(resource_count)" == "$before" ]]; then
    pass "deleting the environment left the resource"
  else
    fail "environment delete changed the resource ($state)"
  fi
else
  fail "environment delete did not reach ABSENT"
fi

held="$(cli env create held --project "$proj" --idempotency-key m5r-held | awk '{print $1}')"
other="$(cli env create other --project "$proj" --idempotency-key m5r-other | awk '{print $1}')"
held_res="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5r-held-res)"
held_id="$(echo "$held_res" | awk '{print $1}')"
held_gen="$(echo "$held_res" | awk '{print $4}')"
if cli env bind "$held" --project "$proj" --resource "$held_id" --target /data --mode EXCLUSIVE_RW --generation "$held_gen" --idempotency-key m5r-held-bind >/dev/null \
  && configure held m5r-held-config && cli env start held --project "$proj" --idempotency-key m5r-held-start >/dev/null \
  && wait_observed held RUNNING; then
  pass "writer environment reached RUNNING"
else
  fail "writer environment did not reach RUNNING"
fi
if cli env stop held --project "$proj" --idempotency-key m5r-held-stop >/dev/null && wait_observed held STOPPED; then
  left="$(workload_count "$held")"
  if [[ "$left" != "0" ]]; then
    pass "stop left the workload container in place"
  else
    fail "stop removed the workload container"
  fi
else
  fail "writer environment did not stop"
fi
held_binding="$(cli env bindings "$held" --project "$proj" | awk 'NR==1 {print $1, $5}')"
revoking="$(cli env unbind "${held_binding%% *}" --project "$proj" --generation "${held_binding##* }" --idempotency-key m5r-held-unbind)"
if [[ "$(echo "$revoking" | awk '{print $4}')" == "REVOKING" ]]; then
  pass "unbind stayed REVOKING"
else
  fail "unbind state: $revoking"
fi
if cli env bind "$other" --project "$proj" --resource "$held_id" --target /data --mode EXCLUSIVE_RW --generation "$held_gen" --idempotency-key m5r-other-early >/tmp/aic-m5-runtime-early.err 2>&1; then
  fail "exclusive bind was accepted while the old container existed"
else
  pass "exclusive bind was rejected while the old container existed"
fi
if cli env delete held --project "$proj" --idempotency-key m5r-held-delete >/dev/null && wait_observed held ABSENT; then
  if [[ "$(workload_count "$held")" == "0" ]] && cli env bind "$other" --project "$proj" --resource "$held_id" --target /data --mode EXCLUSIVE_RW --generation "$held_gen" --idempotency-key m5r-other-late >/dev/null; then
    pass "exclusive bind was accepted after detach"
  else
    fail "exclusive bind stayed refused after detach"
  fi
else
  fail "writer environment was not deleted"
fi

gap="$(cli env create gap --project "$proj" --idempotency-key m5r-gap | awk '{print $1}')"
gap_res="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5r-gap-res)"
gap_id="$(echo "$gap_res" | awk '{print $1}')"
gap_gen="$(echo "$gap_res" | awk '{print $4}')"
rows_before="$(resource_count)"
if cli env bind "$gap" --project "$proj" --resource "$gap_id" --target /data --mode READ_ONLY --generation "$gap_gen" --idempotency-key m5r-gap-bind >/dev/null \
  && configure gap m5r-gap-config; then
  failpoint="after_storage_intent_commit"
  if start_daemon && cli env start gap --project "$proj" --idempotency-key m5r-gap-start >/dev/null && crash_at_failpoint; then
    rm -rf "$storage/resources/$gap_id/payload"
    failpoint=""
    if start_daemon; then
      sleep 2
      if [[ "$(observed gap)" == "RUNNING" ]]; then
        fail "environment reached RUNNING after the payload was removed"
      else
        pass "missing payload was not recreated for the runtime"
      fi
      got="$(cli storage get "$gap_id" 2>/dev/null | awk '{print $1,$3}')"
      if [[ "$got" == "$gap_id READY" || "$got" == "$gap_id RECOVERY_REQUIRED" ]] && [[ "$(resource_count)" == "$rows_before" ]]; then
        pass "missing payload left the resource row in place"
      else
        fail "resource row after missing payload: ${got:-absent} count=$(resource_count)"
      fi
    else
      fail "aicd did not restart after the missing payload"
    fi
  else
    fail "daemon did not stop after the mount plan was committed"
  fi
else
  fail "missing-payload environment was not prepared"
fi
failpoint=""
cli env delete gap --project "$proj" --idempotency-key m5r-gap-delete >/dev/null || true

mount_fail() {
  local point="$1" name="$2"
  local env_id res id gen rows
  env_id="$(cli env create "$name" --project "$proj" --idempotency-key "m5r-$name" | awk '{print $1}')"
  res="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key "m5r-$name-res")"
  id="$(echo "$res" | awk '{print $1}')"
  gen="$(echo "$res" | awk '{print $4}')"
  rows="$(resource_count)"
  if ! cli env bind "$env_id" --project "$proj" --resource "$id" --target /data --mode READ_ONLY --generation "$gen" --idempotency-key "m5r-$name-bind" >/dev/null \
    || ! configure "$name" "m5r-$name-config"; then
    fail "$point setup failed"
    return
  fi
  failpoint="$point"
  if ! start_daemon || ! cli env start "$name" --project "$proj" --idempotency-key "m5r-$name-start" >/dev/null || ! crash_at_failpoint; then
    fail "$point did not stop the daemon"
    failpoint=""
    start_daemon || true
    return
  fi
  failpoint=""
  if ! start_daemon; then
    fail "$point restart failed"
    return
  fi
  if wait_observed "$name" RUNNING && [[ "$(workload_count "$env_id")" == "1" && "$(resource_count)" == "$rows" ]]; then
    pass "$point recovered one workload and the same resources"
  else
    fail "$point recovery observed=$(observed "$name") workloads=$(workload_count "$env_id") resources=$(resource_count)"
  fi
  cli env delete "$name" --project "$proj" --idempotency-key "m5r-$name-delete" >/dev/null || true
  wait_observed "$name" ABSENT || true
}

mount_fail after_mount_create_before_inspect mount-create
mount_fail after_mount_inspect_before_commit mount-inspect

detach_env="$(cli env create detach --project "$proj" --idempotency-key m5r-detach | awk '{print $1}')"
detach_res="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5r-detach-res)"
detach_id="$(echo "$detach_res" | awk '{print $1}')"
detach_gen="$(echo "$detach_res" | awk '{print $4}')"
rows_before="$(resource_count)"
if cli env bind "$detach_env" --project "$proj" --resource "$detach_id" --target /data --mode READ_ONLY --generation "$detach_gen" --idempotency-key m5r-detach-bind >/dev/null \
  && configure detach m5r-detach-config && cli env start detach --project "$proj" --idempotency-key m5r-detach-start >/dev/null \
  && wait_observed detach RUNNING; then
  failpoint="after_detach_before_release"
  if start_daemon && cli env delete detach --project "$proj" --idempotency-key m5r-detach-delete >/dev/null && crash_at_failpoint; then
    failpoint=""
    if start_daemon && wait_observed detach ABSENT; then
      state="$(cli storage get "$detach_id" | awk '{print $3}')"
      if [[ "$state" == "READY" && "$(resource_count)" == "$rows_before" && "$(workload_count "$detach_env")" == "0" ]]; then
        pass "detach crash released the runtime and kept the resource"
      else
        fail "detach recovery state=$state resources=$(resource_count) workloads=$(workload_count "$detach_env")"
      fi
    else
      fail "detach restart did not reach ABSENT"
    fi
  else
    fail "daemon did not stop after detach"
  fi
else
  fail "detach environment did not reach RUNNING"
fi

echo "failures=$fails"
[[ "$fails" == 0 ]]
