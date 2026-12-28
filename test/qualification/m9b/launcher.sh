#!/usr/bin/env bash
# ADR-0006 gates 3, 5, and 7 that M1 left open. Lab VM only.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
driver="$dir/aic-m1-driver"
launcher="$dir/aic-launcher"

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

json_get() {
  python3 -c 'import json,sys
try:
    obj=json.load(sys.stdin)
except Exception:
    print("")
    raise SystemExit
val=obj
for key in sys.argv[1:]:
    val=val.get(key, "") if isinstance(val, dict) else ""
if isinstance(val, bool):
    print("true" if val else "false")
else:
    print("" if val is None else val)' "$@"
}

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
log="$base/aicd.log"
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
cleanup_spike() {
  docker ps -aq --filter label=aic.spike=m1 | xargs -r docker rm -f >/dev/null 2>&1 || true
}
trap 'stop_daemon; cleanup_spike; lab_reset' EXIT

start_daemon() {
  local failpoint="${1:-}"
  stop_daemon
  rm -f "$base/aic.sock"
  if [[ -n "$failpoint" ]]; then
    AIC_FAILPOINT="$failpoint" "$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
      --launcher "$launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17461 --ca-dir "$base/ca" \
      --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" >>"$log" 2>&1 &
  else
    "$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
      --launcher "$launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17461 --ca-dir "$base/ca" \
      --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" >>"$log" 2>&1 &
  fi
  pid="$!"
  until_true 20 test -S "$base/aic.sock"
}

crash_at_failpoint() {
  local n=80
  while ((n-- > 0)); do
    if grep -q 'converge: .*failpoint' "$log"; then
      kill -9 "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
      pid=""
      rm -f "$base/aic.sock"
      return 0
    fi
    sleep 0.25
  done
  return 1
}

observed() { [[ "$(cli env get "$env_id" 2>/dev/null | awk 'NR==1 {print $4}')" == "$1" ]]; }
job_is() { [[ "$(cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}')" == "$2" ]]; }
workload() { docker ps -aq --no-trunc --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1; }
# After a daemon restart the environment can be RUNNING before the sidecar
# session is back. Job submit then fails with supervisor is not connected.
ready_for_job() {
  until_true 60 observed RUNNING || return 1
  local n=40 out id
  while ((n-- > 0)); do
    out="$(cli job run --project "$proj" --env web --log-max-bytes 256 --idempotency-key "ln-ready-$RANDOM" -- true 2>/dev/null || true)"
    id="$(awk '{print $1}' <<<"$out")"
    if [[ -n "$id" && "$id" != aic: ]] && until_true 20 job_is "$id" SUCCEEDED; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}
run_job() {
  local key="$1"
  shift
  local n=40 out id
  while ((n-- > 0)); do
    out="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key "$key" -- "$@" 2>/dev/null || true)"
    id="$(awk '{print $1}' <<<"$out")"
    if [[ -n "$id" && "$id" != aic: ]]; then
      echo "$id"
      return 0
    fi
    sleep 0.5
  done
  return 1
}

# ADR-0006 requires OpenStdin, StdinOnce, and Tty to be checked on the Docker
# Engine in use. docker inspect is that observation.
inspect_stdio() {
  local cid="$1" label="$2"
  local open once tty
  open="$(docker inspect -f '{{.Config.OpenStdin}}' "$cid" 2>/dev/null || true)"
  once="$(docker inspect -f '{{.Config.StdinOnce}}' "$cid" 2>/dev/null || true)"
  tty="$(docker inspect -f '{{.Config.Tty}}' "$cid" 2>/dev/null || true)"
  if [[ "$open" == true && "$once" == false && "$tty" == false ]]; then
    pass "ADR-0006 gate 3 docker inspect reports OpenStdin=true StdinOnce=false Tty=false on the $label"
  else
    fail "ADR-0006 gate 3 docker inspect $label OpenStdin=${open:-missing} StdinOnce=${once:-missing} Tty=${tty:-missing}"
  fi
}

# Gate 3: close only the attach input side.
cleanup_spike
out="$("$driver" create --image alpine --name m9b-eof --launcher "$launcher")"
cid="$(printf '%s' "$out" | json_get container_id)"
if [[ -n "$cid" ]]; then
  inspect_stdio "$cid" "spike container"
fi
if [[ -n "$cid" ]] && "$driver" hello --id "$cid" --epoch 1 >/dev/null; then
  eof="$("$driver" eof --id "$cid" --epoch 1 --attempt eof1 || true)"
  if [[ -z "$(printf '%s' "$eof" | json_get error)" ]] \
    && [[ "$(printf '%s' "$eof" | json_get group_empty)" == "true" ]] \
    && docker inspect -f '{{.State.Running}}' "$cid" | grep -qx true; then
    pass "ADR-0006 gate 3 stdin EOF left the job running until a later attach cancelled it"
  else
    fail "ADR-0006 gate 3 stdin EOF: ${eof:-missing}"
  fi
  "$driver" rm --id "$cid" >/dev/null || true
else
  fail "ADR-0006 gate 3 stdin EOF container did not start"
fi

# Gate 5: durable intent write.
: >"$log"
if start_daemon after_attempt_commit; then
  ws="$(cli workspace create ln --idempotency-key ln-ws | awk '{print $1}')"
  proj="$(cli project create ln --workspace "$ws" --idempotency-key ln-proj | awk '{print $1}')"
  env_id="$(cli env create web --project "$proj" --idempotency-key ln-env | awk '{print $1}')"
  cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key ln-cfg >/dev/null
  cli env start web --project "$proj" --idempotency-key ln-start >/dev/null
  if until_true 60 observed RUNNING; then
    # Do not probe with a separate job: after_attempt_commit would stop that probe
    # before Launch. Retry this submission until the supervisor accepts it.
    job="$(run_job ln-intent sh -c 'echo once >> /tmp/intent')"
    if [[ -n "$job" ]] && crash_at_failpoint; then
      attempts="$(sql "SELECT count(*) FROM attempts WHERE job_id = '$job'")"
      attempt_id="$(sql "SELECT id FROM attempts WHERE job_id = '$job'")"
      status="$(sql "SELECT status FROM jobs WHERE id = '$job'")"
      cid="$(workload)"
      ran=0
      if [[ -n "$cid" ]] && docker exec "$cid" test -f /tmp/intent; then
        ran=1
      fi
      if [[ "$attempts" == 1 && -n "$attempt_id" && "$status" == STARTING && "$ran" == 0 ]] && start_daemon && until_true 60 job_is "$job" SUCCEEDED; then
        lines="$(docker exec "$(workload)" cat /tmp/intent | wc -l | tr -d ' ')"
        attempts="$(sql "SELECT count(*) FROM attempts WHERE job_id = '$job'")"
        again="$(sql "SELECT id FROM attempts WHERE job_id = '$job'")"
        if [[ "$lines" == 1 && "$attempts" == 1 && "$again" == "$attempt_id" ]]; then
          pass "ADR-0006 gate 5 durable intent write ran the command once"
        else
          fail "ADR-0006 gate 5 durable intent write lines=$lines attempts=$attempts attempt=$again"
        fi
      else
        fail "ADR-0006 gate 5 durable intent write attempts=${attempts:-missing} status=${status:-missing} ran=$ran"
      fi
    else
      fail "ADR-0006 gate 5 durable intent write did not stop at the failpoint job=${job:-missing}"
      tail -n 40 "$log" >&2 || true
    fi
  else
    fail "ADR-0006 gate 5 durable intent write environment did not start"
  fi
else
  fail "ADR-0006 gate 5 durable intent write daemon did not listen"
fi

# Gate 5: completion record.
stop_daemon
: >"$log"
if start_daemon after_completion_observe && until_true 60 observed RUNNING; then
  job="$(run_job ln-complete sh -c 'echo once >> /tmp/complete')"
  if [[ -n "$job" ]] && crash_at_failpoint; then
    status="$(sql "SELECT status FROM jobs WHERE id = '$job'")"
    attempts="$(sql "SELECT count(*) FROM attempts WHERE job_id = '$job'")"
    attempt_id="$(sql "SELECT id FROM attempts WHERE job_id = '$job'")"
    cid="$(workload)"
    ran=0
    lines=0
    if [[ -n "$cid" ]] && docker exec "$cid" test -f /tmp/complete; then
      ran=1
      lines="$(docker exec "$cid" cat /tmp/complete | wc -l | tr -d ' ')"
    fi
    if [[ "$status" != SUCCEEDED && "$status" != FAILED && "$status" != LOST && "$ran" == 1 && "$lines" == 1 && "$attempts" == 1 && -n "$attempt_id" ]] && start_daemon; then
      if until_true 60 job_is "$job" SUCCEEDED; then
        lines="$(docker exec "$(workload)" cat /tmp/complete 2>/dev/null | wc -l | tr -d ' ')"
        attempts="$(sql "SELECT count(*) FROM attempts WHERE job_id = '$job'")"
        again="$(sql "SELECT id FROM attempts WHERE job_id = '$job'")"
        if [[ "$attempts" == 1 && "$lines" == 1 && "$again" == "$attempt_id" ]]; then
          pass "ADR-0006 gate 5 completion record recovered without running the command again"
        else
          fail "ADR-0006 gate 5 completion record lines=$lines attempts=$attempts attempt=$again status=$(cli job get "$job" | awk '{print $2}')"
        fi
      else
        fail "ADR-0006 gate 5 completion record stayed $(cli job get "$job" | awk '{print $2}')"
      fi
    else
      fail "ADR-0006 gate 5 completion record stored ${status:-missing} ran=$ran before the crash"
    fi
  else
    fail "ADR-0006 gate 5 completion record did not stop at the failpoint job=${job:-missing}"
    tail -n 40 "$log" >&2 || true
  fi
else
  fail "ADR-0006 gate 5 completion record daemon did not listen"
fi

# Gate 7: the job user cannot read the launcher directory.
stop_daemon
if start_daemon && ready_for_job; then
  job="$(run_job ln-uid id -u)"
  until_true 30 job_is "$job" SUCCEEDED || true
  uid="$(cli job logs "$job" 2>/dev/null | tr -d '[:space:]')"
  cid="$(workload)"
  if [[ -n "$cid" ]]; then
    inspect_stdio "$cid" "product workload"
  else
    fail "ADR-0006 gate 3 product workload was missing for docker inspect"
  fi
  if [[ -n "$uid" ]] && docker exec "$cid" test -d /run/aic-launcher; then
    if docker exec -u "$uid" "$cid" ls /run/aic-launcher >/tmp/aic-ln-dir.err 2>&1; then
      fail "ADR-0006 gate 7 the job user read /run/aic-launcher"
    else
      pass "ADR-0006 gate 7 the job user cannot read /run/aic-launcher"
    fi
  else
    fail "ADR-0006 gate 7 launcher directory or job uid was missing uid=${uid:-missing}"
  fi
else
  fail "ADR-0006 gate 7 environment was not running"
fi

echo "launcher: $fails failed"
[[ "$fails" == 0 ]]
