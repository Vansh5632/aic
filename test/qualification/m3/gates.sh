#!/usr/bin/env bash
# M3 gates. Binaries and migrations/ sit next to this script.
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
image="${M3_IMAGE:-alpine:latest}"
sidecar_image="${M3_SIDECAR_IMAGE:-debian:bookworm-slim}"
ca=""
fails=0
pid=""
socket=""
db=""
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
  local reuse="${1:-}"
  stop_daemon
  if [[ "$reuse" != reuse ]]; then
    local tmp
    tmp="$(mktemp -d)"
    socket="$tmp/aic.sock"
    db="$tmp/aic.db"
    ca="$tmp/ca"
    storage="$tmp/storage"
    import="$tmp/import"
    mkdir -m 0700 "$storage" "$import"
  fi
  if [[ -n "${M3_DAEMON_ENV:-}" ]]; then
    # shellcheck disable=SC2086
    env $M3_DAEMON_ENV "$aicd" \
      --socket "$socket" --db "$db" --migrations "$migrations" \
      --launcher "$launcher" \
      --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 \
      --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$ca" \
      --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" &
  else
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
  fi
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
  local status=""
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

wait_terminal() {
  local id="$1"
  local status=""
  for _ in $(seq 1 60); do
    status="$(job_status "$id")"
    case "$status" in
      SUCCEEDED|FAILED|CANCELED|TIMED_OUT|LOST) echo "$status"; return 0 ;;
    esac
    sleep 0.5
  done
  echo "job $id stayed ${status:-unknown}" >&2
  return 1
}

# Every other flag is present, so the refusal must name the missing one.
refuse_without() {
  local missing="$1" label="$2" out child i
  local tmp
  tmp="$(mktemp -d)"
  mkdir -m 0700 "$tmp/storage" "$tmp/import"
  local all=(--socket "$tmp/aic.sock" --db "$tmp/aic.db" --migrations "$migrations" --launcher "$launcher"
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s --job-uid 65534 --job-gid 65534
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864
    --sidecar-pids 64 --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$tmp/ca"
    --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s "${LAB_ARGS[@]}")
  local args=()
  for ((i = 0; i < ${#all[@]}; i++)); do
    if [[ "${all[i]}" == "--$missing" ]]; then i=$((i + 1)); continue; fi
    args+=("${all[i]}")
  done
  timeout 5 "$aicd" "${args[@]}" >"$tmp/out" 2>&1
  child=$?
  out="$(cat "$tmp/out")"
  if [[ "$child" -ne 0 && "$child" -ne 124 && "$out" == *"$missing is required"* ]]; then
    pass "aicd refuses to start when $label is unset"
  else
    fail "aicd without $missing exited $child: $out"
  fi
}
for flag in job-cancel-grace runtime-stop-grace termination-verify sidecar-image; do
  refuse_without "$flag" "$flag"
done

if ! start_daemon; then
  fail "aicd did not listen"
  echo "failures=$fails"
  exit 1
fi
pass "aicd started with the lab durations and uid 65534"

ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key m3-ws | awk '{print $1}')"
proj="$("$aic" --socket "$socket" project create demo --workspace "$ws" --idempotency-key m3-proj | awk '{print $1}')"
"$aic" --socket "$socket" env create web --project "$proj" --idempotency-key m3-env >/dev/null
if "$aic" --socket "$socket" env create web --project "$proj" --idempotency-key m3-env-dup >/tmp/aic-m3-dup.err 2>&1; then
  fail "duplicate environment name was accepted"
else
  pass "duplicate environment name is rejected"
fi

if "$aic" --socket "$socket" env config web --project "$proj" --image "$image" --idempotency-key m3-noconfig >/tmp/aic-m3-nolimit.err 2>&1; then
  fail "config without limits was accepted"
else
  pass "config without explicit limits is rejected"
fi

if "$aic" --socket "$socket" env start web --project "$proj" --idempotency-key m3-nostart >/tmp/aic-m3-nostart.err 2>&1; then
  fail "start without configuration was accepted"
else
  pass "start without image and limits is rejected"
fi

if "$aic" --socket "$socket" env config web --project "$proj" --image missing:no-such --cpu-millis 100 --memory-bytes 67108864 --pids 32 --idempotency-key m3-missing-image >/dev/null \
  && "$aic" --socket "$socket" env start web --project "$proj" --idempotency-key m3-missing-start >/tmp/aic-m3-missing-start.err 2>&1; then
  fail "start of a missing image was accepted"
elif docker image inspect missing:no-such >/dev/null 2>&1; then
  fail "a missing image was pulled"
else
  pass "start of a missing local image is rejected and does not pull"
fi
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m3-config >/dev/null

if "$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 400 --memory-bytes 67108864 --pids 32 --idempotency-key m3-config >/tmp/aic-m3-conflict.err 2>&1; then
  fail "same idempotency key accepted a different limit"
else
  pass "same idempotency key with a different limit conflicts"
fi

if ! "$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m3-image >/dev/null; then
  fail "image baseline config was rejected"
elif "$aic" --socket "$socket" env config web --project "$proj" --image other:not-local --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m3-image >/tmp/aic-m3-image.err 2>&1; then
  fail "same idempotency key accepted a different image"
else
  pass "same idempotency key with a different image conflicts"
fi

if ! "$aic" --socket "$socket" env start web --project "$proj" --idempotency-key m3-start >/dev/null; then
  fail "start of a local image was rejected"
elif wait_observed web "$proj" RUNNING; then
  pass "environment reached RUNNING"
else
  fail "environment did not reach RUNNING"
  "$aic" --socket "$socket" env status web --project "$proj" || true
fi

job="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m3-echo -- echo hello-m3 | awk '{print $1}')"
if wait_job "$job" SUCCEEDED; then
  pass "job echo finished SUCCEEDED"
else
  fail "job echo did not finish SUCCEEDED"
  "$aic" --socket "$socket" job get "$job" || true
fi
if "$aic" --socket "$socket" job logs "$job" | grep -q hello-m3; then
  pass "job logs returned the offset read"
else
  fail "job logs did not contain the job output"
fi
left="$("$aic" --socket "$socket" job logs "$job" --offset 0 --max-bytes 5)"
right="$("$aic" --socket "$socket" job logs "$job" --offset 5 --max-bytes 8)"
if [[ "$left" == "hello" && "$right" == "-m3"* ]]; then
  pass "two log readers saw their own offsets"
else
  fail "log offsets diverged left=$(printf %q "$left") right=$(printf %q "$right")"
fi

if "$aic" --socket "$socket" job run --project "$proj" --env web --idempotency-key m3-nolog -- echo omitted >/tmp/aic-m3-nolog.err 2>&1; then
  fail "a job without log_max_bytes was accepted"
else
  pass "omitting log_max_bytes is rejected"
fi

follow="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m3-follow -- sh -c 'echo one; sleep 2; echo two' | awk '{print $1}')"
saw_one=0
for _ in $(seq 1 40); do
  "$aic" --socket "$socket" job logs "$follow" >/tmp/aic-m3-follow-once.out 2>/dev/null || true
  if grep -q one /tmp/aic-m3-follow-once.out && [[ "$(job_status "$follow")" == "RUNNING" ]]; then
    saw_one=1
    break
  fi
  sleep 0.2
done
if [[ "$saw_one" != 1 ]]; then
  fail "the first log line was not visible while the job was running ($(job_status "$follow"))"
elif timeout 20 "$aic" --socket "$socket" job logs -f "$follow" >/tmp/aic-m3-follow.out; then
  if grep -q one /tmp/aic-m3-follow.out && grep -q two /tmp/aic-m3-follow.out; then
    pass "job logs -f repeated the offset read"
  else
    fail "job logs -f missed output"
  fi
else
  fail "job logs -f did not finish"
fi
wait_job "$follow" SUCCEEDED >/dev/null || fail "follow job did not finish"

trunc="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 32 --idempotency-key m3-trunc -- yes | awk '{print $1}')"
trunc_ok=0
if [[ -z "$trunc" ]]; then
  fail "truncation job was not submitted"
else
  for _ in $(seq 1 40); do
    "$aic" --socket "$socket" job logs "$trunc" --max-bytes 64 >/tmp/aic-m3-trunc.out 2>/tmp/aic-m3-trunc.err || true
    bytes="$(wc -c </tmp/aic-m3-trunc.out | tr -d ' ')"
    if grep -qx truncated /tmp/aic-m3-trunc.err && [[ "$(job_status "$trunc")" == "RUNNING" && "$bytes" -le 32 ]]; then
      trunc_ok=1
      break
    fi
    sleep 0.2
  done
  if [[ "$trunc_ok" == 1 ]]; then
    pass "log_max_bytes discarded output while the job kept running"
  else
    fail "truncation was not reported for a running job ($(job_status "$trunc"))"
  fi
  "$aic" --socket "$socket" job cancel "$trunc" --idempotency-key m3-trunc-cancel >/dev/null || true
  wait_terminal "$trunc" >/dev/null || fail "truncated job did not finish"
fi

live="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 128 --idempotency-key m3-live -- sh -c 'echo once >> /tmp/live; sleep 8' | awk '{print $1}')"
if [[ -z "$live" ]] || ! wait_job "$live" RUNNING; then
  fail "live job did not reach RUNNING ($(job_status "$live"))"
else
  kill -9 "$pid" || true
  wait "$pid" 2>/dev/null || true
  pid=""
  if start_daemon reuse && wait_job "$live" SUCCEEDED; then
    web_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'web' AND desired_state != 'DELETED'")"
    cid="$(docker ps -aq --filter "label=aic.environment_id=${web_id}" --filter "label=aic.role=workload" | head -1)"
    lines="$(docker exec "$cid" cat /tmp/live | wc -l | tr -d ' ')"
    attempts="$("$sql" "$db" "SELECT COUNT(*) FROM attempts WHERE job_id = '$live'")"
    if [[ "$lines" == 1 && "$attempts" == 1 ]]; then
      pass "restart during a running job finished SUCCEEDED once"
    else
      fail "running-job restart lines=$lines attempts=$attempts"
    fi
  else
    fail "running job did not finish SUCCEEDED after restart"
  fi
fi

long="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m3-sleep -- sleep 30 | awk '{print $1}')"
if "$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m3-second -- echo no >/tmp/aic-m3-second.err 2>&1; then
  fail "a second managed job was accepted"
else
  pass "a second managed job is rejected"
fi
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key m3-stop >/dev/null
if status="$(wait_terminal "$long")"; then
  web_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'web'")"
  cid="$(docker ps -aq --filter "label=aic.environment_id=${web_id}" --filter "label=aic.role=workload" | head -1)"
  if [[ -n "$cid" ]]; then
    pass "job reached $status before the container was removed"
  else
    fail "container was removed before the job outcome was checked"
  fi
else
  fail "stopped job did not reach a terminal state"
fi

if ! wait_observed web "$proj" STOPPED; then
  fail "environment did not stop"
else
  pass "environment reached STOPPED"
fi
gen="$("$sql" "$db" "SELECT MAX(generation) FROM runtime_instances")"
snap="$("$sql" "$db" "SELECT cpu_millis FROM runtime_configs ORDER BY cpu_millis")"
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 250 --memory-bytes 67108864 --pids 32 --idempotency-key m3-recfg >/dev/null
"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key m3-restart >/dev/null
if wait_observed web "$proj" RUNNING; then
  gen2="$("$sql" "$db" "SELECT MAX(generation) FROM runtime_instances")"
  snap2="$("$sql" "$db" "SELECT cpu_millis FROM runtime_configs ORDER BY cpu_millis")"
  if [[ "$gen" == "$gen2" && "$snap" == "$snap2" ]]; then
    pass "start kept the generation and the snapshot"
  else
    fail "start changed generation or snapshot ($gen -> $gen2) ($snap -> $snap2)"
  fi
else
  fail "restart did not reach RUNNING"
fi

"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key m3-stop2 >/dev/null
wait_observed web "$proj" STOPPED || true
"$aic" --socket "$socket" env recreate web --project "$proj" --image "$image" --cpu-millis 300 --memory-bytes 67108864 --pids 32 --idempotency-key m3-recreate >/dev/null
env_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'web' AND NOT (desired_state = 'DELETED' AND observed_state = 'ABSENT')")"
if wait_observed web "$proj" RUNNING; then
  gen3="$("$sql" "$db" "SELECT MAX(generation) FROM runtime_instances")"
  still="$("$sql" "$db" "SELECT id FROM environments WHERE id = '$env_id'")"
  if [[ "$gen3" != "$gen" && "$still" == "$env_id" ]]; then
    pass "recreate kept the environment id and allocated a new generation"
  else
    fail "recreate id=$still generation $gen -> $gen3"
  fi
else
  fail "recreate did not reach RUNNING"
fi

# Restart during an authorized termination.
cancel_job="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 1024 --idempotency-key m3-cancel-job -- sleep 60 | awk '{print $1}')"
"$aic" --socket "$socket" job cancel "$cancel_job" --idempotency-key m3-cancel >/dev/null
deadlines="$("$sql" "$db" "SELECT job_cancel_grace_ms || ' ' || runtime_stop_grace_ms || ' ' || termination_verify_ms || ' ' || verify_deadline FROM terminations WHERE job_id = '$cancel_job'")"
kill -9 "$pid" || true
wait "$pid" 2>/dev/null || true
pid=""
if ! start_daemon reuse; then
  fail "aicd did not restart after cancellation"
else
  deadlines2="$("$sql" "$db" "SELECT job_cancel_grace_ms || ' ' || runtime_stop_grace_ms || ' ' || termination_verify_ms || ' ' || verify_deadline FROM terminations WHERE job_id = '$cancel_job'")"
  immediate="$("$aic" --socket "$socket" job get "$cancel_job" | awk '{print $2}')"
  if [[ "$deadlines" == "$deadlines2" && "$deadlines" == 10000\ 15000\ 5000\ * && "$immediate" != "CANCELED" && "$immediate" != "TIMED_OUT" && "$immediate" != "SUCCEEDED" ]]; then
    pass "restart resumed the stored termination deadlines without inventing an outcome"
  else
    fail "termination resume deadlines='$deadlines2' status=$immediate"
  fi
  if "$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 1024 --idempotency-key m3-while-cancel -- echo later >/tmp/aic-m3-while.err 2>&1; then
    fail "a new job was accepted while termination was unverified"
  else
    pass "admission stays closed while termination is unverified"
  fi
fi

# Name reuse after verified deletion of an environment that never started.
"$aic" --socket "$socket" env create old --project "$proj" --idempotency-key m3-old >/dev/null
old_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'old'")"
"$aic" --socket "$socket" env delete old --project "$proj" --idempotency-key m3-del-old >/dev/null
if "$aic" --socket "$socket" env create old --project "$proj" --idempotency-key m3-old2 >/dev/null; then
  new_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'old' AND NOT (desired_state = 'DELETED' AND observed_state = 'ABSENT')")"
  if [[ -n "$new_id" && "$new_id" != "$old_id" ]]; then
    pass "name is reusable after verified deletion and the id is new"
  else
    fail "name reuse kept or lost the id ($old_id -> $new_id)"
  fi
else
  fail "name was not reusable after verified deletion"
fi

stop_daemon
remove_containers
db=""
M3_DAEMON_ENV="AIC_FAILPOINT=after_launch_dispatch" start_daemon || { fail "failpoint daemon did not start"; echo "failures=$fails"; exit "$fails"; }
unset M3_DAEMON_ENV
ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key m3-fp-ws | awk '{print $1}')"
proj="$("$aic" --socket "$socket" project create demo --workspace "$ws" --idempotency-key m3-fp-proj | awk '{print $1}')"
"$aic" --socket "$socket" env create web --project "$proj" --idempotency-key m3-fp-env >/dev/null
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m3-fp-cfg >/dev/null
"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key m3-fp-start >/dev/null
if ! wait_observed web "$proj" RUNNING; then
  fail "failpoint environment did not start"
else
  fp_job="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 128 --idempotency-key m3-fp-job -- sh -c 'echo once >> /tmp/out' | awk '{print $1}')"
  sleep 2
  kill -9 "$pid" || true
  wait "$pid" 2>/dev/null || true
  pid=""
  if start_daemon reuse && wait_job "$fp_job" SUCCEEDED; then
    web_id="$("$sql" "$db" "SELECT id FROM environments WHERE name = 'web' AND desired_state != 'DELETED'")"
    cid="$(docker ps -aq --filter "label=aic.environment_id=${web_id}" --filter "label=aic.role=workload" | head -1)"
    lines="$(docker exec "$cid" cat /tmp/out | wc -l | tr -d ' ')"
    attempts="$("$sql" "$db" "SELECT COUNT(*) FROM attempts WHERE job_id = '$fp_job'")"
    if [[ "$lines" == 1 && "$attempts" == 1 ]]; then
      pass "launch dispatched once across the failpoint and the restart"
    else
      fail "failpoint recovery lines=$lines attempts=$attempts"
    fi
  else
    fail "job did not finish after the launch failpoint"
  fi
fi

echo "failures=$fails"
exit "$fails"
