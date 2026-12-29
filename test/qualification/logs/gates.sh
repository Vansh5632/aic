#!/usr/bin/env bash
# Stopped-container log gates. Binaries and migrations/ sit next to this script.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"
aicd="$dir/aicd"
aic="$dir/aic"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
sql="$dir/m3-sql"
migrations="$dir/migrations"
image="${LOGS_IMAGE:-alpine:latest}"
sidecar_image="${LOGS_SIDECAR_IMAGE:-debian:bookworm-slim}"
fails=0
pid=""
socket=""
db=""
ca=""
storage=""
import=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

stop_daemon() {
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    pid=""
  fi
}

remove_containers() {
  if [[ -n "${db:-}" && -x "$sql" ]]; then
    ids="$("$sql" "$db" "SELECT id FROM environments" 2>/dev/null || true)"
    for id in $ids; do
      docker ps -aq --filter "label=aic.environment_id=$id" | xargs -r docker rm -f >/dev/null 2>&1 || true
    done
  fi
}
trap 'stop_daemon; remove_containers' EXIT

start_daemon() {
  local tmp
  tmp="$(mktemp -d)"
  socket="$tmp/aic.sock"
  db="$tmp/aic.db"
  ca="$tmp/ca"
  storage="$tmp/storage"
  import="$tmp/import"
  mkdir -m 0700 "$storage" "$import"
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" &
  pid="$!"
  for _ in $(seq 1 50); do
    [[ -S "$socket" ]] && return 0
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

wait_observed() {
  local name="$1" project="$2" want="$3"
  for _ in $(seq 1 60); do
    local line
    line="$("$aic" --socket "$socket" env status "$name" --project "$project" 2>/dev/null | awk 'NR==1 {print $4}')"
    if [[ "$line" == "$want" ]]; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

job_status() {
  "$aic" --socket "$socket" job get "$1" 2>/dev/null | awk '{print $2}'
}

wait_job() {
  local id="$1" want="$2"
  for _ in $(seq 1 60); do
    if [[ "$(job_status "$id")" == "$want" ]]; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

wait_terminal() {
  local id="$1"
  for _ in $(seq 1 60); do
    case "$(job_status "$id")" in
      SUCCEEDED|FAILED|CANCELED|TIMED_OUT|LOST) return 0 ;;
    esac
    sleep 0.5
  done
  return 1
}

workload_id() {
  local env_id="$1"
  docker ps -aq --filter "label=aic.environment_id=${env_id}" --filter "label=aic.role=workload" | head -1
}

if ! start_daemon; then
  fail "aicd did not listen"
  echo "failures=$fails"
  exit 1
fi

ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key logs-ws | awk '{print $1}')"
proj="$("$aic" --socket "$socket" project create demo --workspace "$ws" --idempotency-key logs-proj | awk '{print $1}')"
"$aic" --socket "$socket" env create web --project "$proj" --idempotency-key logs-env >/dev/null
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key logs-cfg >/dev/null
"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key logs-start >/dev/null
if ! wait_observed web "$proj" RUNNING; then
  fail "environment did not reach RUNNING"
  echo "failures=$fails"
  exit "$fails"
fi

job="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key logs-echo -- echo hello-logs | awk '{print $1}')"
if ! wait_job "$job" SUCCEEDED; then
  fail "echo job did not finish SUCCEEDED"
fi
live="$("$aic" --socket "$socket" job logs "$job")"
if [[ "$live" == *hello-logs* ]]; then
  pass "live log read returned the job output"
else
  fail "live log read did not contain the job output"
fi

"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key logs-stop >/dev/null
if ! wait_observed web "$proj" STOPPED; then
  fail "environment did not stop"
fi
stopped="$("$aic" --socket "$socket" job logs "$job")"
if [[ "$stopped" == "$live" ]]; then
  pass "stopped container returned the same bytes as the live read"
else
  fail "stopped log diverged live=$(printf %q "$live") stopped=$(printf %q "$stopped")"
fi
off0="$("$aic" --socket "$socket" job logs "$job" --offset 0 --max-bytes 5)"
if [[ "$off0" == "hello" ]]; then
  pass "stopped container honored offset 0"
else
  fail "offset 0 returned $(printf %q "$off0")"
fi
off5="$("$aic" --socket "$socket" job logs "$job" --offset 5 --max-bytes 8)"
if [[ "$off5" == "-logs"* ]]; then
  pass "stopped container honored a later offset"
else
  fail "later offset returned $(printf %q "$off5")"
fi
if [[ "$stopped" == "$live" && -n "$stopped" ]]; then
  pass "stopped container reported complete after the file was consumed"
else
  fail "stopped read did not consume the file"
fi

short="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 32 --idempotency-key logs-short -- echo short | awk '{print $1}')"
# The environment is stopped, so this job starts it again.
if ! wait_observed web "$proj" RUNNING; then
  fail "environment did not start for the short log job"
fi
wait_job "$short" SUCCEEDED || fail "short log job did not finish"
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key logs-stop-short >/dev/null
wait_observed web "$proj" STOPPED || fail "environment did not stop after the short log"
"$aic" --socket "$socket" job logs "$short" >/tmp/aic-logs-short.out 2>/tmp/aic-logs-short.err || true
if grep -qx truncated /tmp/aic-logs-short.err; then
  fail "short log was reported truncated after the stop"
else
  pass "shorter log was not reported truncated after the stop"
fi

exact="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 32 --idempotency-key logs-exact -- sh -c 'i=0; while [ "$i" -lt 32 ]; do printf a; i=$((i+1)); done' | awk '{print $1}')"
wait_observed web "$proj" RUNNING || fail "environment did not start for the exact-size job"
wait_job "$exact" SUCCEEDED || fail "exact-size job did not finish"
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key logs-stop-exact >/dev/null
wait_observed web "$proj" STOPPED || fail "environment did not stop after the exact-size log"
"$aic" --socket "$socket" job logs "$exact" >/tmp/aic-logs-exact.out 2>/tmp/aic-logs-exact.err || true
if grep -qx truncated /tmp/aic-logs-exact.err; then
  pass "exact-size log was reported truncated after the stop"
else
  fail "exact-size log was not reported truncated after the stop"
fi

over="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 32 --idempotency-key logs-over -- yes | awk '{print $1}')"
wait_observed web "$proj" RUNNING || fail "environment did not start for the overflow job"
trunc_live=0
for _ in $(seq 1 40); do
  "$aic" --socket "$socket" job logs "$over" --max-bytes 64 >/tmp/aic-logs-over-live.out 2>/tmp/aic-logs-over-live.err || true
  if grep -qx truncated /tmp/aic-logs-over-live.err; then
    trunc_live=1
    break
  fi
  sleep 0.2
done
if [[ "$trunc_live" == 1 ]]; then
  pass "discarded output was reported truncated while the launcher could answer"
else
  fail "live overflow was not reported truncated"
fi
"$aic" --socket "$socket" job cancel "$over" --idempotency-key logs-over-cancel >/dev/null || true
wait_terminal "$over" || fail "overflow job did not finish"
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key logs-stop-over >/dev/null
wait_observed web "$proj" STOPPED || fail "environment did not stop after the overflow job"
"$aic" --socket "$socket" job logs "$over" >/tmp/aic-logs-over.out 2>/tmp/aic-logs-over.err || true
if grep -qx truncated /tmp/aic-logs-over.err; then
  pass "overflowed log was reported truncated after the stop"
else
  fail "overflowed log was not reported truncated after the stop"
fi

follow="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key logs-follow -- sh -c 'echo one; sleep 8; echo two' | awk '{print $1}')"
wait_observed web "$proj" RUNNING || fail "environment did not start for the follow job"
(
  timeout 25 "$aic" --socket "$socket" job logs -f "$follow" >/tmp/aic-logs-follow.out
  echo $? >/tmp/aic-logs-follow.rc
) &
follow_pid=$!
sleep 1
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key logs-stop-follow >/dev/null
wait "$follow_pid" || true
wait_observed web "$proj" STOPPED || true
if [[ "$(cat /tmp/aic-logs-follow.rc 2>/dev/null || echo 1)" == 0 ]] && grep -q one /tmp/aic-logs-follow.out; then
  pass "job logs -f ended after the container stopped"
else
  fail "job logs -f did not end after the container stopped"
fi

"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key logs-restart >/dev/null
if wait_observed web "$proj" RUNNING; then
  restarted="$("$aic" --socket "$socket" job logs "$job" || true)"
  if [[ "$restarted" == "$live" ]]; then
    pass "start of the same container still returned the old job log"
  else
    fail "restarted container log diverged $(printf %q "$restarted")"
  fi
else
  fail "environment did not start again"
fi

old_job="$job"
"$aic" --socket "$socket" env recreate web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key logs-recreate >/dev/null
wait_observed web "$proj" RUNNING || fail "recreate did not reach RUNNING"
if "$aic" --socket "$socket" job logs "$old_job" >/tmp/aic-logs-recreate.out 2>/tmp/aic-logs-recreate.err; then
  fail "recreate still returned a log"
elif grep -q 'log no longer available' /tmp/aic-logs-recreate.err; then
  pass "recreate reported log no longer available"
else
  fail "recreate error was $(tr '\n' ' ' </tmp/aic-logs-recreate.err)"
fi

# New job on the recreated runtime, then replace its log while stopped.
newjob="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key logs-new -- echo after-recreate | awk '{print $1}')"
wait_job "$newjob" SUCCEEDED || fail "post-recreate job did not finish"
# Docker does not copy a directory over a file, so this log is replaced while
# the container still runs.
dirjob="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key logs-dir -- echo directory | awk '{print $1}')"
wait_job "$dirjob" SUCCEEDED || fail "directory job did not finish"
dirlog="/run/aic-launcher/$("$sql" "$db" "SELECT id FROM attempts WHERE job_id = '$dirjob'").log"
env_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'web' AND desired_state != 'DELETED'")"
dirplaced=""
docker exec -u 0 "$(workload_id "$env_id")" sh -c "test -f '$dirlog' && rm '$dirlog' && mkdir '$dirlog'" && dirplaced=1
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key logs-stop-new >/dev/null
wait_observed web "$proj" STOPPED || fail "environment did not stop before the archive refusals"
env_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'web' AND desired_state != 'DELETED'")"
attempt="$("$sql" "$db" "SELECT id FROM attempts WHERE job_id = '$newjob'")"
cid="$(workload_id "$env_id")"
tmpdir="$(mktemp -d)"
ln -s /etc/passwd "$tmpdir/${attempt}.log"
if [[ -n "$cid" ]] && docker cp "$tmpdir/${attempt}.log" "$cid:/run/aic-launcher/${attempt}.log"; then
  if "$aic" --socket "$socket" job logs "$newjob" >/tmp/aic-logs-symlink.out 2>/tmp/aic-logs-symlink.err; then
    fail "symlink log was served"
  elif grep -q 'log archive refused' /tmp/aic-logs-symlink.err; then
    pass "symlink in place of the log was refused"
  else
    fail "symlink error was $(tr '\n' ' ' </tmp/aic-logs-symlink.err)"
  fi
else
  fail "could not place a symlink in the stopped container"
fi
rm -rf "$tmpdir"
if [[ -n "$dirplaced" ]]; then
  if "$aic" --socket "$socket" job logs "$dirjob" >/tmp/aic-logs-dir.out 2>/tmp/aic-logs-dir.err; then
    fail "directory log was served"
  elif grep -q 'log archive refused\|log no longer available' /tmp/aic-logs-dir.err; then
    pass "directory in place of the log was refused"
  else
    fail "directory error was $(tr '\n' ' ' </tmp/aic-logs-dir.err)"
  fi
else
  fail "could not place a directory in the container"
fi

"$aic" --socket "$socket" env delete web --project "$proj" --idempotency-key logs-delete >/dev/null
for _ in $(seq 1 60); do
  state="$("$aic" --socket "$socket" env status web --project "$proj" 2>/dev/null | awk 'NR==1 {print $4}')"
  [[ "$state" == "ABSENT" ]] && break
  sleep 0.5
done
if "$aic" --socket "$socket" job logs "$newjob" >/tmp/aic-logs-delete.out 2>/tmp/aic-logs-delete.err; then
  fail "delete still returned a log"
elif grep -q 'log no longer available' /tmp/aic-logs-delete.err; then
  pass "delete reported log no longer available"
else
  fail "delete error was $(tr '\n' ' ' </tmp/aic-logs-delete.err)"
fi

echo "failures=$fails"
exit "$fails"
