#!/usr/bin/env bash
# Certificate renewal gates. Binaries and migrations/ sit next to this script.
# The short lifetime and renew-before values are experimental fixtures.
# They are not platform defaults.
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
image="${CERTS_IMAGE:-alpine:latest}"
sidecar_image="${CERTS_SIDECAR_IMAGE:-debian:bookworm-slim}"
cert_lifetime=30s
renew_before=10s
fails=0
pid=""
socket=""
db=""
ca=""
storage=""
import=""
export_root=""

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

if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "workload image $image is not local"
fi
if ! docker image inspect "$sidecar_image" >/dev/null 2>&1; then
  fail "sidecar image $sidecar_image is not local"
fi

observed() {
  "$aic" --socket "$socket" env status "$1" --project "$2" 2>/dev/null | awk 'NR==1 {print $4}'
}

supervisor_state() {
  "$aic" --socket "$socket" env status "$1" --project "$2" 2>/dev/null | awk 'NR==2 {print $2}'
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

job_status() {
  "$aic" --socket "$socket" job get "$1" 2>/dev/null | awk '{print $2}'
}

wait_job() {
  local id="$1" want="$2"
  for _ in $(seq 1 80); do
    [[ "$(job_status "$id")" == "$want" ]] && return 0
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

file_serial() {
  openssl x509 -in "$1" -noout -serial 2>/dev/null | cut -d= -f2 | tr 'A-F' 'a-f' | sed 's/^0*//'
}

sidecar_flags() {
  printf '%s\n' \
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime "$cert_lifetime" --control-port 7443 --ca-dir "$ca"
}

start_daemon() {
  local reuse="${1:-}"
  local failpoint="${2:-}"
  stop_daemon
  if [[ "$reuse" != reuse ]]; then
    local tmp
    tmp="$(mktemp -d)"
    socket="$tmp/aic.sock"
    db="$tmp/aic.db"
    ca="$tmp/ca"
    storage="$tmp/storage"
    import="$tmp/import"
    export_root="/var/tmp/aic-certs-exports-$$"
    mkdir -m 0700 "$storage" "$import"
    install -d -m 0700 "$export_root"
  fi
  if [[ -n "$failpoint" ]]; then
    export AIC_FAILPOINT="$failpoint"
  else
    unset AIC_FAILPOINT || true
  fi
  # shellcheck disable=SC2046
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    $(sidecar_flags) \
    --storage-root "$storage" --import-root "$import" --export-root "$export_root" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" \
    --sidecar-cert-renew-before "$renew_before" &
  pid="$!"
  for _ in $(seq 1 50); do
    if [[ -S "$socket" ]] && kill -0 "$pid" 2>/dev/null; then
      unset AIC_FAILPOINT || true
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      unset AIC_FAILPOINT || true
      return 1
    fi
    sleep 0.1
  done
  unset AIC_FAILPOINT || true
  return 1
}

# CR-01: missing and too-long renew-before are refused. The binary has no default.
refuse_tmp="$(mktemp -d)"
mkdir -m 0700 "$refuse_tmp/storage" "$refuse_tmp/import"
refuse_args=(
  --socket "$refuse_tmp/aic.sock" --db "$refuse_tmp/aic.db" --migrations "$migrations"
  --launcher "$launcher"
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s
  --job-uid 65534 --job-gid 65534
  --sidecar "$sidecar" --sidecar-image "$sidecar_image"
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$refuse_tmp/ca"
  --storage-root "$refuse_tmp/storage" --import-root "$refuse_tmp/import" --git-clone-timeout 60s
)
filtered=()
skip_next=0
for arg in "${LAB_ARGS[@]}"; do
  if [[ "$skip_next" -eq 1 ]]; then
    skip_next=0
    continue
  fi
  if [[ "$arg" == "--sidecar-cert-renew-before" ]]; then
    skip_next=1
    continue
  fi
  filtered+=("$arg")
done
timeout 5 "$aicd" "${refuse_args[@]}" "${filtered[@]}" >"$refuse_tmp/missing.out" 2>&1
missing_status=$?
missing_out="$(cat "$refuse_tmp/missing.out")"
if [[ "$missing_status" -ne 0 && "$missing_status" -ne 124 && "$missing_out" == *"sidecar-cert-renew-before is required"* ]]; then
  pass "CR-01 aicd refuses to start when sidecar-cert-renew-before is missing"
else
  fail "CR-01 missing renew-before exited $missing_status: $missing_out"
fi
timeout 5 "$aicd" "${refuse_args[@]}" "${filtered[@]}" --sidecar-cert-renew-before 24h >"$refuse_tmp/long.out" 2>&1
long_status=$?
long_out="$(cat "$refuse_tmp/long.out")"
if [[ "$long_status" -ne 0 && "$long_status" -ne 124 && "$long_out" == *"sidecar-cert-renew-before must be shorter than the certificate lifetime"* ]]; then
  pass "CR-01 aicd refuses to start when sidecar-cert-renew-before is not shorter than the lifetime"
else
  fail "CR-01 too-long renew-before exited $long_status: $long_out"
fi

if ! start_daemon; then
  fail "aicd did not listen"
  echo "failures=$fails"
  exit 1
fi

ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key certs-ws | awk '{print $1}')"
proj="$("$aic" --socket "$socket" project create demo --workspace "$ws" --idempotency-key certs-proj | awk '{print $1}')"
"$aic" --socket "$socket" env create web --project "$proj" --idempotency-key certs-env >/dev/null
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key certs-config >/dev/null
"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key certs-start >/dev/null
if ! wait_observed web "$proj" RUNNING || ! wait_supervisor web "$proj" connected; then
  fail "environment did not reach RUNNING with a connected supervisor"
  echo "failures=$fails"
  exit "$fails"
fi

env_id="$("$aic" --socket "$socket" env status web --project "$proj" | awk 'NR==1 {print $1}')"
runtime="$("$sql" "$db" "SELECT id FROM runtime_instances WHERE environment_id = '${env_id}' ORDER BY generation DESC LIMIT 1")"
generation="$("$sql" "$db" "SELECT generation FROM runtime_instances WHERE id = '${runtime}'")"
old_serial="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${runtime}'")"
old_not_after="$("$sql" "$db" "SELECT sidecar_cert_not_after FROM runtime_instances WHERE id = '${runtime}'")"
workload="$(docker ps -aq --filter "label=aic.environment_id=${env_id}" --filter "label=aic.role=workload" | head -1)"
cert_copy="$(mktemp -d)"
cp -a "$ca/runtimes/$runtime/." "$cert_copy/" || true

job="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key certs-job -- sleep 45 | awk '{print $1}')"
renewed=""
for _ in $(seq 1 40); do
  serial="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${runtime}'")"
  if [[ -n "$serial" && "$serial" != "$old_serial" ]]; then
    renewed=1
    break
  fi
  sleep 1
done
status="$(job_status "$job")"
if [[ -n "$renewed" && ( "$status" == "RUNNING" || "$status" == "SUCCEEDED" ) ]]; then
  pass "CR-02 job ran across renewal"
else
  fail "CR-02 job status ${status:-missing} renewed ${renewed:-no}"
fi
workload_after="$(docker ps -aq --filter "label=aic.environment_id=${env_id}" --filter "label=aic.role=workload" | head -1)"
if [[ -n "$workload" && "$workload" == "$workload_after" ]]; then
  pass "CR-02 workload container id unchanged"
else
  fail "CR-02 workload container changed from ${workload:-missing} to ${workload_after:-missing}"
fi
generation_after="$("$sql" "$db" "SELECT generation FROM runtime_instances WHERE id = '${runtime}'")"
if [[ "$generation_after" == "$generation" ]]; then
  pass "CR-02 runtime generation unchanged"
else
  fail "CR-02 generation changed from ${generation} to ${generation_after}"
fi
if [[ -n "$renewed" ]]; then
  pass "CR-02 stored serial changed"
else
  fail "CR-02 stored serial did not change"
fi

deadline="$(date -u -d "$old_not_after" +%s 2>/dev/null || true)"
now="$(date -u +%s)"
if [[ -n "$deadline" ]]; then
  wait_s=$((deadline - now + 1))
  if [[ "$wait_s" -gt 0 ]]; then
    sleep "$wait_s"
  fi
fi
wait_job "$job" SUCCEEDED || true
if "$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key certs-job-2 -- echo after >/tmp/aic-certs-job2.err 2>&1; then
  pass "CR-03 second job accepted after the original expiry"
else
  fail "CR-03 second job was rejected after the original expiry"
  cat /tmp/aic-certs-job2.err || true
fi

endpoint="$(control_endpoint || true)"
old_claim="$("$claim" --endpoint "$endpoint" --certs "$cert_copy" --environment-id "$env_id" --runtime-id "$runtime" --generation "$generation" 2>/tmp/aic-certs-old.err || true)"
if [[ "$old_claim" == "accepted" ]]; then
  fail "CR-05 previous certificate authenticated a new dial"
else
  pass "CR-05 previous certificate refused on a new dial"
fi

"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key certs-stop >/dev/null || true
wait_observed web "$proj" STOPPED || true
# Delete through the API. An allocation whose container vanished blocks every new start.
"$aic" --socket "$socket" env delete web --project "$proj" --idempotency-key certs-delete >/dev/null || true
# A deleted environment has no name to look up, so this reads the row.
web_state=""
for _ in $(seq 1 60); do
  web_state="$("$sql" "$db" "SELECT observed_state FROM environments WHERE id = '${env_id}'")"
  [[ "$web_state" == ABSENT ]] && break
  sleep 0.5
done
if [[ "$web_state" != ABSENT ]]; then
  fail "environment web was not deleted before CR-04 (state ${web_state:-missing})"
fi
stop_daemon

# CR-04: failpoint after the certificate write, then kill and restart.
if ! start_daemon reuse after_sidecar_renew_cert; then
  fail "CR-04 failpoint daemon did not listen"
else
  fp_ws="$("$aic" --socket "$socket" workspace create lab --idempotency-key certs-fp-ws | awk '{print $1}')"
  fp_proj="$("$aic" --socket "$socket" project create demo --workspace "$fp_ws" --idempotency-key certs-fp-proj | awk '{print $1}')"
  "$aic" --socket "$socket" env create brief --project "$fp_proj" --idempotency-key certs-fp-env >/dev/null
  "$aic" --socket "$socket" env config brief --project "$fp_proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key certs-fp-config >/dev/null
  "$aic" --socket "$socket" env start brief --project "$fp_proj" --idempotency-key certs-fp-start >/dev/null
  if wait_observed brief "$fp_proj" RUNNING && wait_supervisor brief "$fp_proj" connected; then
    fp_id="$("$aic" --socket "$socket" env status brief --project "$fp_proj" | awk 'NR==1 {print $1}')"
    fp_runtime="$("$sql" "$db" "SELECT id FROM runtime_instances WHERE environment_id = '${fp_id}' ORDER BY generation DESC LIMIT 1")"
    fp_old="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${fp_runtime}'")"
    fp_workload="$(docker ps -aq --filter "label=aic.environment_id=${fp_id}" --filter "label=aic.role=workload" | head -1)"
    hit=""
    for _ in $(seq 1 40); do
      disk="$(file_serial "$ca/runtimes/$fp_runtime/client.crt")"
      stored="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${fp_runtime}'")"
      if [[ -n "$disk" && -n "$stored" && "$disk" != "$fp_old" && "$stored" == "$fp_old" ]]; then
        hit=1
        break
      fi
      sleep 1
    done
    kill -9 "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    pid=""
    if [[ -z "$hit" ]]; then
      fail "CR-04 failpoint did not leave the old serial beside a new certificate"
    elif start_daemon reuse && wait_supervisor brief "$fp_proj" connected; then
      recovered="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${fp_runtime}'")"
      disk="$(file_serial "$ca/runtimes/$fp_runtime/client.crt")"
      fp_workload_after="$(docker ps -aq --filter "label=aic.environment_id=${fp_id}" --filter "label=aic.role=workload" | head -1)"
      if [[ -n "$recovered" && "$recovered" != "$fp_old" && "$recovered" == "$disk" ]]; then
        pass "CR-04 crash after the certificate write recovered"
      else
        fail "CR-04 recovered serial ${recovered:-missing} disk ${disk:-missing}"
      fi
      if [[ "$(supervisor_state brief "$fp_proj")" == "connected" ]]; then
        pass "CR-04 sidecar registered after recovery"
      else
        fail "CR-04 sidecar did not register after recovery"
      fi
      if [[ "$fp_workload" != "$fp_workload_after" ]]; then
        fail "CR-04 workload container id changed"
      fi
    else
      fail "CR-04 restart did not recover the supervisor"
    fi
  else
    fail "CR-04 environment did not reach RUNNING with a connected supervisor"
    "$aic" --socket "$socket" env status brief --project "$fp_proj" || true
    docker ps -a --filter label=aic.environment_id --format '{{.Names}} {{.Status}} {{.Labels}}' || true
    docker ps -aq --filter label=aic.role=sidecar | xargs -r -n1 docker logs --tail 5 || true
  fi
fi

# CR-06: a closed barrier does not renew. Restart recovery opens the barrier.
"$aic" --socket "$socket" env stop brief --project "$fp_proj" --idempotency-key certs-fp-stop >/dev/null || true
wait_observed brief "$fp_proj" STOPPED || true
stop_daemon
if ! start_daemon reuse after_barrier_commit; then
  fail "CR-06 barrier failpoint daemon did not listen"
else
  "$aic" --socket "$socket" backup create certs-bar >/tmp/aic-certs-backup.err 2>&1 || true
  bar_serial="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${fp_runtime}'")"
  # Wait past the stored expiry, so a renewal was due while the barrier was closed.
  bar_until="$("$sql" "$db" "SELECT sidecar_cert_not_after FROM runtime_instances WHERE id = '${fp_runtime}'")"
  bar_wait=$(($(date -u -d "$bar_until" +%s) - $(date -u +%s) + 3))
  if [[ "$bar_wait" -gt 0 ]]; then
    sleep "$bar_wait"
  fi
  closed="$("$sql" "$db" "SELECT closed FROM maintenance_barrier WHERE id = 1")"
  during="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${fp_runtime}'")"
  if [[ "$closed" == "1" && -n "$bar_until" && "$during" == "$bar_serial" ]]; then
    pass "CR-06 closed barrier did not renew"
  else
    fail "CR-06 barrier closed=${closed:-missing} serial ${during:-missing}"
    cat /tmp/aic-certs-backup.err || true
  fi
  stop_daemon
  if start_daemon reuse; then
    opened=""
    for _ in $(seq 1 20); do
      closed="$("$sql" "$db" "SELECT closed FROM maintenance_barrier WHERE id = 1")"
      if [[ "$closed" == "0" ]]; then
        opened=1
        break
      fi
      sleep 0.5
    done
    renewed_after=""
    for _ in $(seq 1 40); do
      serial="$("$sql" "$db" "SELECT sidecar_cert_serial FROM runtime_instances WHERE id = '${fp_runtime}'")"
      not_after="$("$sql" "$db" "SELECT sidecar_cert_not_after FROM runtime_instances WHERE id = '${fp_runtime}'")"
      if [[ -n "$serial" && "$serial" != "$bar_serial" ]]; then
        renewed_after=1
        break
      fi
      sleep 1
    done
    if [[ -n "$opened" && -n "$renewed_after" ]]; then
      pass "CR-06 renewal ran after the barrier opened"
    else
      fail "CR-06 barrier opened=${opened:-no} renewed=${renewed_after:-no} not_after=${not_after:-missing}"
    fi
  else
    fail "CR-06 daemon did not restart after the closed barrier"
  fi
fi

echo "failures=$fails"
exit "$fails"
