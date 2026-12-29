#!/usr/bin/env bash
# Interactive terminal gates. Run only on the lab VM.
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
image="${TERMINAL_IMAGE:-alpine:latest}"
sidecar_image="${TERMINAL_SIDECAR_IMAGE:-debian:bookworm-slim}"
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

held_input=""
held_output=""
trap 'stop_daemon; remove_containers; rm -f "$held_input" "$held_output"' EXIT

sidecar_flags() {
  printf '%s\n' \
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$ca"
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
    mkdir -m 0700 "$storage" "$import" "$ca"
  fi
  # LAB_ARGS includes the terminal flags from lab/pool-args.sh.
  # shellcheck disable=SC2046
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    $(sidecar_flags) \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" &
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

wait_observed() {
  local name="$1" project="$2" want="$3"
  for _ in $(seq 1 60); do
    [[ "$(observed "$name" "$project")" == "$want" ]] && return 0
    sleep 0.5
  done
  return 1
}

wait_supervisor() {
  local name="$1" project="$2"
  for _ in $(seq 1 60); do
    state="$("$aic" --socket "$socket" env status "$name" --project "$project" 2>/dev/null | awk 'NR==2 {print $2}')"
    [[ "$state" == "connected" ]] && return 0
    sleep 0.5
  done
  return 1
}

if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "workload image $image is not local"
  exit 1
fi
if ! docker image inspect "$sidecar_image" >/dev/null 2>&1; then
  fail "sidecar image $sidecar_image is not local"
  exit 1
fi

if ! start_daemon; then
  fail "aicd started with the terminal flags"
  exit 1
fi
pass "aicd started with the terminal flags"

ws="$("$aic" --socket "$socket" workspace create termws --idempotency-key term-ws | awk '{print $1}')"
proj="$("$aic" --socket "$socket" project create termproj --workspace "$ws" --idempotency-key term-proj | awk '{print $1}')"
"$aic" --socket "$socket" env create web --project "$proj" --idempotency-key term-env >/dev/null
"$aic" --socket "$socket" env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 64 --idempotency-key term-config >/dev/null
"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key term-start >/dev/null

if wait_observed web "$proj" RUNNING; then
  pass "environment web reached RUNNING"
else
  fail "environment web reached RUNNING"
  exit 1
fi
if ! wait_supervisor web "$proj"; then
  fail "supervisor connected"
  exit 1
fi

# A background command reads /dev/null, which would end a terminal at once.
# The script holds the pipe open, so these terminals stay open until ended.
held_input="$(mktemp -u /tmp/aic-term-hold.XXXXXX)"
mkfifo "$held_input"
exec 8<>"$held_input"
held_output="$(mktemp -u /tmp/aic-term-unread.XXXXXX)"
mkfifo "$held_output"
exec 7<>"$held_output"

wrappers() {
  docker exec "$cid" sh -c 'ps -o args= | grep "[a]ic-launcher terminal" || true'
}

# A later "nothing is left" check means something only if a terminal ran.
require_wrapper() {
  for _ in $(seq 1 20); do
    [[ -n "$(wrappers)" ]] && return 0
    sleep 0.25
  done
  fail "a terminal was open before: $1"
}

out="$(printf 'echo terminal-ok\nexit 7\n' | "$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh)"
status=$?
if [[ "$out" == *"terminal-ok"* && "$status" == 7 ]]; then
  pass "input, output, and exit code work"
else
  fail "input, output, and exit code work (status=$status out=$out)"
fi

if printf 'stty size\n' | "$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh | grep -Eq '[0-9]+ [0-9]+'; then
  pass "resize path reports a window size"
else
  fail "resize path reports a window size"
fi

mib="$("$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh -c 'dd if=/dev/zero bs=1024 count=1024 2>/dev/null' | wc -c)"
if [[ "$mib" -eq 1048576 ]]; then
  pass "one MiB of terminal output arrives complete"
else
  fail "one MiB of terminal output arrives complete (got $mib)"
fi

# Half-close: the pipe closes after the command is sent. Output and exit must remain.
half="$(printf 'echo half-close-ok\nexit 9\n' | "$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh)"
half_status=$?
if [[ "$half" == *"half-close-ok"* && "$half_status" == 9 ]]; then
  pass "client half-close keeps output and the observed exit"
else
  fail "client half-close keeps output and the observed exit (status=$half_status out=$half)"
fi

# The pause lets stty leave line mode, which drops input past 4095 bytes a line.
got="$({ sleep 2; head -c 262144 /dev/zero | tr '\0' 'Z'; } | "$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh -c 'stty raw -echo; head -c 262144' | wc -c)"
if [[ "$got" -eq 262144 ]]; then
  pass "256 KiB of terminal input arrives complete"
else
  fail "256 KiB of terminal input arrives complete (got $got)"
fi

cid="$(docker ps -q --filter label=aic.environment_id --filter label=aic.role=workload | head -n1)"
if [[ -z "$cid" ]]; then
  fail "workload container id is visible"
else
  pass "workload container id is visible"
fi

# The identity check needs a live wrapper. Open one in the background.
"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh <"$held_input" >/tmp/aic-term-id.out 2>&1 &
term_pid=$!
sleep 1
status_file="$(docker exec "$cid" sh -c 'for p in /proc/[0-9]*; do
  cmd=$(tr "\0" " " < "$p/cmdline" 2>/dev/null || true)
  case "$cmd" in
    "/bin/sh ") awk "/^Uid:/{print \$2} /^CapEff:/{print \$2} /^NoNewPrivs:/{print \$2}" "$p/status"; break ;;
  esac
done')"
uid="$(echo "$status_file" | sed -n '1p')"
capeff="$(echo "$status_file" | sed -n '2p')"
nnp="$(echo "$status_file" | sed -n '3p')"
kill -TERM "$term_pid" 2>/dev/null || true
wait "$term_pid" 2>/dev/null || true
project_uid="$("$sql" "$db" "SELECT project_uid FROM projects WHERE id = '$proj'")"
if [[ -n "$project_uid" && "$uid" == "$project_uid" && "$capeff" == "0000000000000000" && "$nnp" == "1" ]]; then
  pass "shell has the project UID, no capabilities and NoNewPrivs"
else
  fail "shell has the project UID, no capabilities and NoNewPrivs (uid=$uid want=$project_uid CapEff=$capeff NoNewPrivs=$nnp)"
fi

"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh <"$held_input" >/tmp/aic-term-cli.out 2>&1 &
cli_pid=$!
require_wrapper "killing the CLI"
kill -KILL "$cli_pid" 2>/dev/null || true
wait "$cli_pid" 2>/dev/null || true
sleep 2
left="$(wrappers)"
if [[ -z "$left" ]]; then
  pass "killing the CLI leaves no terminal process behind"
else
  fail "killing the CLI leaves no terminal process behind ($left)"
fi

"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh <"$held_input" >/tmp/aic-term-aicd.out 2>&1 &
cli_pid=$!
require_wrapper "killing aicd"
kill -KILL "$pid" 2>/dev/null || true
wait "$pid" 2>/dev/null || true
pid=""
sleep 2
left="$(wrappers)"
kill -KILL "$cli_pid" 2>/dev/null || true
wait "$cli_pid" 2>/dev/null || true
if [[ -z "$left" ]]; then
  pass "killing aicd leaves no terminal process behind"
else
  fail "killing aicd leaves no terminal process behind ($left)"
fi

if ! start_daemon reuse; then
  fail "aicd restarted after the crash gate"
  exit 1
fi
pass "aicd restarted after the crash gate"
if ! wait_observed web "$proj" RUNNING; then
  fail "environment web still RUNNING after aicd restart"
fi
if ! wait_supervisor web "$proj"; then
  fail "supervisor connected after aicd restart"
fi

"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh -c 'sleep 30 & wait' <"$held_input" >/tmp/aic-term-bg.out 2>&1 &
term_pid=$!
require_wrapper "cancelling a job"
job_id="$("$aic" --socket "$socket" job run --project "$proj" --env web --log-max-bytes 1024 --idempotency-key term-job -- sleep 30 | awk '{print $1}')"
"$aic" --socket "$socket" job cancel "$job_id" --idempotency-key term-cancel >/dev/null
canceled=0
for _ in $(seq 1 40); do
  st="$("$aic" --socket "$socket" job get "$job_id" | awk '{print $2}')"
  if [[ "$st" == "CANCELED" ]]; then
    canceled=1
    break
  fi
  sleep 0.25
done
kill -TERM "$term_pid" 2>/dev/null || true
wait "$term_pid" 2>/dev/null || true
if [[ "$canceled" == 1 ]]; then
  pass "a job can be cancelled to CANCELED while a terminal runs a background process"
else
  fail "a job can be cancelled to CANCELED while a terminal runs a background process"
fi

"$sql" "$db" "UPDATE maintenance_barrier SET closed = 1 WHERE id = 1"
if "$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/true >/tmp/aic-term-bar.out 2>&1; then
  fail "a closed barrier refuses new terminals"
elif grep -q maintenance /tmp/aic-term-bar.out; then
  pass "a closed barrier refuses new terminals"
else
  fail "a closed barrier refuses new terminals ($(cat /tmp/aic-term-bar.out))"
fi
"$sql" "$db" "UPDATE maintenance_barrier SET closed = 0 WHERE id = 1"

"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key term-start2 >/dev/null || true
wait_observed web "$proj" RUNNING || true
"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh <"$held_input" >/tmp/aic-term-stop.out 2>&1 &
term_pid=$!
require_wrapper "stopping the environment"
"$aic" --socket "$socket" env stop web --project "$proj" --idempotency-key term-stop >/dev/null
if wait_observed web "$proj" STOPPED; then
  pass "a stop with a terminal open completes"
else
  fail "a stop with a terminal open completes"
fi
for _ in $(seq 1 40); do
  kill -0 "$term_pid" 2>/dev/null || break
  sleep 0.25
done
if ! kill -0 "$term_pid" 2>/dev/null; then
  pass "environment stop closes the open terminal stream"
else
  fail "environment stop closes the open terminal stream"
  kill -TERM "$term_pid" 2>/dev/null || true
fi

"$aic" --socket "$socket" env start web --project "$proj" --idempotency-key term-start3 >/dev/null || true
wait_observed web "$proj" RUNNING || true
"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh <"$held_input" >/tmp/aic-term-sig.out 2>&1 &
term_pid=$!
# Nobody reads this one. It is the paused screen that must not block shutdown.
"$aic" --socket "$socket" env terminal web --project "$proj" -- /bin/sh -c 'yes' <"$held_input" >"$held_output" 2>&1 &
unread_pid=$!
require_wrapper "stopping aicd"
sleep 2
kill -TERM "$pid" 2>/dev/null || true
stopped=0
for _ in $(seq 1 50); do
  if ! kill -0 "$pid" 2>/dev/null; then
    stopped=1
    break
  fi
  sleep 0.1
done
wait "$pid" 2>/dev/null || true
pid=""
kill -KILL "$term_pid" "$unread_pid" 2>/dev/null || true
wait "$term_pid" "$unread_pid" 2>/dev/null || true
if [[ "$stopped" == 1 ]]; then
  pass "SIGTERM ends aicd while a terminal is open and another is not being read"
else
  fail "SIGTERM ends aicd while a terminal is open and another is not being read"
fi

if [[ "$fails" -ne 0 ]]; then
  echo "FAIL terminal gates: $fails"
  exit 1
fi
echo "PASS terminal gates"
exit 0
