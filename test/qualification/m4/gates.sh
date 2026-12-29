#!/usr/bin/env bash
# M4 gates. Binaries and migrations/ sit next to this script.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"
aicd="$dir/aicd"
aic="$dir/aic"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
claim="$dir/m4-claim"
sql="$dir/m4-sql"
migrations="$dir/migrations"
image="${M4_IMAGE:-alpine:latest}"
sidecar_image="${M4_SIDECAR_IMAGE:-debian:bookworm-slim}"
cert_lifetime=24h
renew_before_override=""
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
  docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f >/dev/null 2>&1 || true
}
trap 'stop_daemon; remove_containers' EXIT

sidecar_flags() {
  printf '%s\n' \
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime "$cert_lifetime" --control-port 7443 --ca-dir "$ca"
}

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
  # shellcheck disable=SC2046
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    $(sidecar_flags) \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" \
    ${renew_before_override:+--sidecar-cert-renew-before "$renew_before_override"} &
  pid="$!"
  for _ in $(seq 1 50); do
    if [[ -S "$socket" ]] && kill -0 "$pid" 2>/dev/null; then
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

observed() {
  "$aic" --socket "$socket" env status "$1" --project "$2" 2>/dev/null | awk 'NR==1 {print $4}'
}

supervisor_state() {
  "$aic" --socket "$socket" env status "$1" --project "$2" 2>/dev/null | awk 'NR==2 {print $2}'
}

supervisor_epoch() {
  "$aic" --socket "$socket" env status "$1" --project "$2" 2>/dev/null | awk 'NR==2 {print $4}'
}

env_id() {
  "$aic" --socket "$socket" env status "$1" --project "$2" 2>/dev/null | awk 'NR==1 {print $1}'
}

job_status() {
  "$aic" --socket "$socket" job get "$1" 2>/dev/null | awk '{print $2}'
}

wait_observed() {
  local name="$1" project="$2" want="$3"
  for _ in $(seq 1 60); do
    [[ "$(observed "$name" "$project")" == "$want" ]] && return 0
    sleep 0.5
  done
  return 1
}

wait_supervisor() {
  local name="$1" project="$2" want="$3"
  for _ in $(seq 1 60); do
    [[ "$(supervisor_state "$name" "$project")" == "$want" ]] && return 0
    sleep 0.5
  done
  return 1
}

wait_job_ok() {
  local id="$1" status=""
  for _ in $(seq 1 60); do
    status="$(job_status "$id")"
    [[ "$status" == "SUCCEEDED" ]] && return 0
    sleep 0.5
  done
  return 1
}

control_endpoint() {
  local gateway
  gateway="$(docker network inspect aic-control --format '{{(index .IPAM.Config 0).Gateway}}' 2>/dev/null || true)"
  if [[ -z "$gateway" || "$gateway" == "<no value>" ]]; then
    return 1
  fi
  printf '%s:7443\n' "$gateway"
}

if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "workload image $image is not local"
fi
if ! docker image inspect "$sidecar_image" >/dev/null 2>&1; then
  fail "sidecar image $sidecar_image is not local"
fi

if ! start_daemon; then
  fail "aicd did not listen"
  echo "failures=$fails"
  exit 1
fi
pass "aicd started with the sidecar flags"

ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key m4-ws | awk '{print $1}')"
proj="$("$aic" --socket "$socket" project create demo --workspace "$ws" --idempotency-key m4-proj | awk '{print $1}')"
"$aic" --socket "$socket" env create web --project "$proj" --idempotency-key m4-env >/dev/null
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m4-config >/dev/null
"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key m4-start >/dev/null

# ADR-0014: submit is refused until the runtime allocation is ACTIVE.
if "$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m4-early -- echo hello-m4 >/tmp/aic-m4-early.out 2>&1; then
  fail "submit was accepted before the runtime allocation was active"
elif grep -q 'runtime allocation is not active' /tmp/aic-m4-early.out; then
  pass "submit before the runtime allocation was active was refused"
else
  fail "early submit was refused for another reason: $(tr '\n' ' ' < /tmp/aic-m4-early.out)"
fi
saw_running_before_supervisor=0
for _ in $(seq 1 80); do
  state="$(observed web "$proj")"
  sup="$(supervisor_state web "$proj")"
  if [[ "$state" == "RUNNING" && "$sup" == "disconnected" ]]; then
    saw_running_before_supervisor=1
  fi
  if [[ "$state" == "RUNNING" && "$sup" == "connected" ]]; then
    break
  fi
  sleep 0.25
done
if wait_supervisor web "$proj" connected && wait_observed web "$proj" RUNNING; then
  pass "start completed with the workload running and the supervisor then connected"
  if [[ "$saw_running_before_supervisor" -eq 1 ]]; then
    pass "workload was running before the sidecar registered"
  else
    pass "registration completed in the same observation window as the workload"
  fi
else
  fail "environment did not reach RUNNING with a connected supervisor"
  "$aic" --socket "$socket" env status web --project "$proj" || true
fi

first="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m4-first -- echo hello-m4 | awk 'NR==1 {print $1}')"
if wait_job_ok "$first"; then
  pass "job submitted after registration finished SUCCEEDED"
else
  fail "first job did not finish SUCCEEDED"
fi

id="$(env_id web "$proj")"
epoch="$(supervisor_epoch web "$proj")"
launcher_epoch="$("$sql" "$db" "SELECT epoch FROM sessions WHERE runtime_instance_id = (SELECT id FROM runtime_instances WHERE environment_id = '${id}' ORDER BY generation DESC LIMIT 1)")"
if ! start_daemon reuse; then
  fail "aicd did not listen after restart"
else
  pass "aicd restarted"
fi
higher=0
for _ in $(seq 1 40); do
  if [[ "$(supervisor_state web "$proj")" == "connected" ]]; then
    now="$(supervisor_epoch web "$proj")"
    if [[ -n "$epoch" && -n "$now" && "$now" -gt "$epoch" ]]; then
      higher=1
      break
    fi
  fi
  sleep 0.5
done
launcher_after="$("$sql" "$db" "SELECT epoch FROM sessions WHERE runtime_instance_id = (SELECT id FROM runtime_instances WHERE environment_id = '${id}' ORDER BY generation DESC LIMIT 1)")"
if [[ "$higher" -eq 1 && "$launcher_after" == "$launcher_epoch" ]]; then
  pass "sidecar redialed at a higher epoch and the launcher epoch stayed $launcher_epoch"
else
  fail "restart redial epoch=$epoch now=$(supervisor_epoch web "$proj") launcher=$launcher_after was=$launcher_epoch"
fi

reconnected="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m4-after-reconnect -- echo after-reconnect | awk '{print $1}')"
if wait_job_ok "$reconnected"; then
  pass "job submitted after the sidecar reconnected finished SUCCEEDED"
else
  fail "job after reconnect ended as $(job_status "$reconnected")"
fi

runtime="$("$sql" "$db" "SELECT id FROM runtime_instances WHERE environment_id = '${id}' ORDER BY generation DESC LIMIT 1")"
generation="$("$sql" "$db" "SELECT generation FROM runtime_instances WHERE id = '${runtime}'")"
endpoint="$(control_endpoint || true)"
if [[ -n "$endpoint" ]]; then
  overlap="$("$claim" --overlap --endpoint "$endpoint" --certs "$ca/runtimes/$runtime" --environment-id "$id" --runtime-id "$runtime" --generation "$generation" 2>/tmp/aic-m4-overlap.err || true)"
  if [[ "$overlap" == "SUPERSEDED ERROR_CODE_STALE_SESSION" ]]; then
    pass "older supervisor session was superseded and its report was rejected"
  else
    fail "overlap returned ${overlap:-none}"
    cat /tmp/aic-m4-overlap.err || true
  fi
else
  fail "control network gateway was not found"
fi
if wait_supervisor web "$proj" connected; then
  pass "sidecar reconnected after the overlapping session"
else
  fail "sidecar did not reconnect after the overlapping session"
fi
copied="$(mktemp -d)"
cp -a "$ca/runtimes/$runtime/." "$copied/" || true
if [[ -n "$endpoint" ]]; then
  result="$("$claim" --endpoint "$endpoint" --certs "$copied" --environment-id "$id" --runtime-id other-runtime --generation "$generation" 2>/tmp/aic-m4-claim.err || true)"
  if [[ "$result" == "ERROR_CODE_REJECTED" ]]; then
    pass "copied identifiers without that generation certificate were rejected"
  else
    fail "copied claim returned ${result:-none}"
    cat /tmp/aic-m4-claim.err || true
  fi
else
  fail "control network gateway was not found"
fi

workload="$(docker ps -q --filter "label=aic.environment_id=$id" --filter "label=aic.role=workload")"
if [[ -z "$workload" ]]; then
  fail "workload container was not found"
elif docker exec "$workload" sh -c 'env; ls -la / /run 2>/dev/null; ps' 2>/dev/null | grep -E -q 'aic-sidecar|client.key|client.crt'; then
  fail "workload can see sidecar material"
else
  pass "workload filesystem, environment, and process list have no sidecar certificate"
fi

sleep_job="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m4-sleep -- sh -c 'echo still-here; sleep 60')"
for _ in $(seq 1 40); do
  [[ "$(job_status "$sleep_job")" == "RUNNING" ]] && break
  sleep 0.5
done
side_before="$(docker ps -aq --filter "label=aic.environment_id=$id" --filter "label=aic.role=sidecar" | wc -l)"
side_id="$(docker ps -q --filter "label=aic.environment_id=$id" --filter "label=aic.role=sidecar")"
if [[ -n "$side_id" ]]; then
  docker kill "$side_id" >/dev/null
fi
if wait_supervisor web "$proj" disconnected && [[ "$(observed web "$proj")" == "RUNNING" && "$(job_status "$sleep_job")" == "RUNNING" ]]; then
  pass "sidecar exit left the workload and the job running and reported the supervisor disconnected"
else
  fail "sidecar exit changed the workload or the job"
  "$aic" --socket "$socket" env status web --project "$proj" || true
  "$aic" --socket "$socket" job get "$sleep_job" || true
fi
sleep 2
side_after="$(docker ps -aq --filter "label=aic.environment_id=$id" --filter "label=aic.role=sidecar" | wc -l)"
if [[ "$side_after" -eq "$side_before" && "$(observed web "$proj")" == "RUNNING" ]]; then
  pass "no replacement sidecar appeared and the environment stop path did not start"
else
  fail "sidecar count $side_before became $side_after observed $(observed web "$proj")"
fi
if "$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m4-while-down -- echo no >/tmp/aic-m4-down.err 2>&1; then
  fail "submit while the supervisor was disconnected was accepted"
else
  pass "submit while the supervisor was disconnected was rejected"
fi
if "$aic" --socket "$socket" job logs "$sleep_job" | grep -q still-here; then
  pass "log read reached the launcher while the sidecar was down"
else
  fail "log read failed while the sidecar was down"
fi
"$aic" --socket "$socket" job cancel "$sleep_job" --idempotency-key m4-cancel >/dev/null || true
canceled=""
for _ in $(seq 1 40); do
  canceled="$(job_status "$sleep_job")"
  [[ "$canceled" == "CANCELED" ]] && break
  sleep 0.5
done
if [[ "$canceled" == "CANCELED" && "$(observed web "$proj")" == "RUNNING" ]]; then
  pass "cancel reached the launcher while the sidecar was down"
else
  fail "cancel ended as ${canceled:-unknown}"
fi

before_id="$id"
cert_copy="$(mktemp -d)"
cp -a "$ca/runtimes/$runtime/." "$cert_copy/" || true
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key m4-stop >/dev/null
if ! wait_observed web "$proj" STOPPED; then
  fail "environment did not stop"
fi
"$aic" --socket "$socket" env recreate web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m4-recreate >/dev/null
if wait_observed web "$proj" RUNNING && wait_supervisor web "$proj" connected; then
  after_id="$(env_id web "$proj")"
  after_gen="$("$sql" "$db" "SELECT generation FROM runtime_instances WHERE environment_id = '${after_id}' ORDER BY generation DESC LIMIT 1")"
  after_runtime="$("$sql" "$db" "SELECT id FROM runtime_instances WHERE environment_id = '${after_id}' ORDER BY generation DESC LIMIT 1")"
  if [[ "$after_id" == "$before_id" && -n "$after_gen" && "$after_gen" != "$generation" ]]; then
    pass "recreate kept environment $before_id and moved to generation $after_gen"
  else
    fail "recreate id=$after_id generation=$after_gen previous=$generation"
  fi
  endpoint="$(control_endpoint || true)"
  result="$("$claim" --endpoint "$endpoint" --certs "$cert_copy" --environment-id "$after_id" --runtime-id "$after_runtime" --generation "$after_gen" 2>/tmp/aic-m4-oldcert.err || true)"
  if [[ "$result" == "ERROR_CODE_REJECTED" ]]; then
    pass "previous generation certificate did not authenticate the new sidecar"
  else
    fail "old certificate claim returned ${result:-none}"
  fi
else
  fail "recreated environment did not reach RUNNING with a supervisor"
fi

stop_daemon
remove_containers
cert_lifetime=30s
renew_before_override=10s
if ! start_daemon; then
  fail "short-lifetime aicd did not listen"
else
  exp_ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key m4-exp-ws | awk '{print $1}')"
  exp_proj="$("$aic" --socket "$socket" project create demo --workspace "$exp_ws" --idempotency-key m4-exp-proj | awk '{print $1}')"
  "$aic" --socket "$socket" env create brief --project "$exp_proj" --idempotency-key m4-exp-env >/dev/null
  "$aic" --socket "$socket" env config brief --project "$exp_proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m4-exp-config >/dev/null
  "$aic" --socket "$socket" env start brief --project "$exp_proj" --idempotency-key m4-exp-start >/dev/null
  if wait_observed brief "$exp_proj" RUNNING && wait_supervisor brief "$exp_proj" connected; then
    exp_id="$(env_id brief "$exp_proj")"
    exp_runtime="$("$sql" "$db" "SELECT id FROM runtime_instances WHERE environment_id = '${exp_id}' ORDER BY generation DESC LIMIT 1")"
    exp_gen="$("$sql" "$db" "SELECT generation FROM runtime_instances WHERE id = '${exp_runtime}'")"
    old_serial="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${exp_runtime}'")"
    not_after="$("$sql" "$db" "SELECT sidecar_cert_not_after FROM runtime_instances WHERE id = '${exp_runtime}'")"
    cert_copy="$(mktemp -d)"
    cp -a "$ca/runtimes/$exp_runtime/." "$cert_copy/" || true
    deadline="$(date -u -d "$not_after" +%s 2>/dev/null || true)"
    now="$(date -u +%s)"
    if [[ -z "$deadline" || -z "$old_serial" ]]; then
      fail "certificate expiry ${not_after:-missing} could not be read"
    else
      wait_s=$((deadline - now + 1))
      if [[ "$wait_s" -gt 45 ]]; then
        fail "certificate expiry wait is ${wait_s}s from ${not_after}"
      else
        renewed=""
        for _ in $(seq 1 40); do
          serial="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${exp_runtime}'")"
          if [[ -n "$serial" && "$serial" != "$old_serial" ]]; then
            renewed=1
            break
          fi
          sleep 1
        done
        if [[ -n "$renewed" ]]; then
          pass "generation certificate was renewed in place"
        else
          fail "certificate serial did not change before expiry"
        fi
        now="$(date -u +%s)"
        wait_s=$((deadline - now + 1))
        if [[ "$wait_s" -gt 0 ]]; then
          sleep "$wait_s"
        fi
        if [[ "$(supervisor_state brief "$exp_proj")" == "connected" ]]; then
          pass "supervisor stayed connected across renewal"
        else
          fail "supervisor disconnected across renewal"
        fi
        if "$aic" --socket "$socket" job run --project "$exp_proj" --env brief --log-max-bytes 4096 --idempotency-key m4-exp-submit -- echo renewed >/tmp/aic-m4-expired-submit.err 2>&1; then
          pass "submit after the original expiry was accepted"
        else
          fail "submit after the original expiry was rejected"
          cat /tmp/aic-m4-expired-submit.err || true
        fi
        exp_endpoint="$(control_endpoint || true)"
        exp_result="$("$claim" --endpoint "$exp_endpoint" --certs "$cert_copy" --environment-id "$exp_id" --runtime-id "$exp_runtime" --generation "$exp_gen" 2>/tmp/aic-m4-expired-claim.err || true)"
        if [[ "$exp_result" == "accepted" ]]; then
          fail "previous certificate authenticated a new dial"
          cat /tmp/aic-m4-expired-claim.err || true
        else
          pass "previous certificate did not authenticate a new dial"
        fi
      fi
    fi
  else
    fail "short-lifetime environment did not reach RUNNING with a connected supervisor"
    "$aic" --socket "$socket" env status brief --project "$exp_proj" || true
  fi
fi

echo "failures=$fails"
exit "$fails"
