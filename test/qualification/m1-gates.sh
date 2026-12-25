#!/usr/bin/env bash
# ADR-0006 gates 1 through 9. Runs inside the lab VM. Prints PASS, FAIL, or NOTRUN.
set -u

versions=/vagrant/lab/versions.env
# shellcheck disable=SC1090
source "$versions"

driver=/vagrant/bin/aic-m1-driver
launcher=/vagrant/bin/aic-launcher
fail_launcher=/vagrant/bin/aic-launcher-failpoints
debian_image="${DEBIAN_IMAGE}"

cleanup() {
  docker ps -aq --filter label=aic.spike=m1 | xargs -r docker rm -f >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup

json_get() {
  python3 -c 'import json,sys
try:
    obj=json.load(sys.stdin)
except Exception:
    print("")
    raise SystemExit
val=obj
for key in sys.argv[1:]:
    if isinstance(val, dict):
        val=val.get(key, "")
    else:
        val=""
        break
if isinstance(val, bool):
    print("true" if val else "false")
elif isinstance(val, list):
    print(len(val))
elif val is None:
    print("")
else:
    print(val)' "$@"
}

run_json() {
  "$driver" "$@"
}

must() {
  local out="$1"
  local err
  err="$(printf '%s' "$out" | json_get error || true)"
  [[ -z "$err" ]]
}

gate_1() {
  local image name id out
  docker pull -q alpine >/dev/null
  docker pull -q "$debian_image" >/dev/null
  docker pull -q gcr.io/distroless/static >/dev/null
  for image in alpine "$debian_image" gcr.io/distroless/static; do
    name="m1g1-$(echo "$image" | tr '/:' '--')"
    out="$(run_json create --image "$image" --name "$name" --launcher "$launcher")" || return 1
    must "$out" || return 1
    id="$(printf '%s' "$out" | json_get container_id)"
    out="$(run_json hello --id "$id" --epoch 1)" || return 1
    must "$out" || return 1
    [[ -n "$(printf '%s' "$out" | json_get launcher_instance_id)" ]] || return 1
    out="$(run_json state --id "$id")" || return 1
    [[ "$(printf '%s' "$out" | json_get running)" == "true" ]] || return 1
    run_json rm --id "$id" >/dev/null || return 1
  done
  out="$(run_json create --image gcr.io/distroless/static --name m1g1-missing --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt missing1 -- /no/such/binary)" || true
  [[ "$(printf '%s' "$out" | json_get phase)" == *START_FAILED* ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1
}

gate_2() {
  local out id pid
  out="$(run_json create --image alpine --name m1g2 --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  "$driver" launch --id "$id" --epoch 1 --attempt sleep600 --hold -- sleep 600 >/tmp/m1g2-launch.json &
  pid=$!
  for _ in $(seq 1 50); do
    if [[ -s /tmp/m1g2-launch.json ]] && must "$(cat /tmp/m1g2-launch.json)"; then
      break
    fi
    sleep 0.1
  done
  must "$(cat /tmp/m1g2-launch.json)" || return 1
  kill -9 "$pid" 2>/dev/null || return 1
  wait "$pid" 2>/dev/null || true
  out="$(run_json inspect --id "$id" --epoch 1 --attempt sleep600)" || return 1
  must "$out" || return 1
  [[ "$(printf '%s' "$out" | json_get phase)" == *RUNNING* ]] || return 1
  out="$(run_json cancel --id "$id" --epoch 1 --attempt sleep600 --grace 500)" || return 1
  must "$out" || return 1
  [[ "$(printf '%s' "$out" | json_get group_empty)" == "true" ]] || return 1
  if docker top "$id" | grep -q sleep; then
    return 1
  fi
  run_json rm --id "$id" >/dev/null || return 1
}

gate_3() {
  local out id
  out="$(run_json create --image alpine --name m1g3 --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json compete --id "$id")" || return 1
  must "$out" || return 1
  [[ "$(printf '%s' "$out" | json_get second_error)" == *STALE_SESSION* ]] || return 1
  [[ "$(printf '%s' "$out" | json_get phase)" == *RUNNING* ]] || return 1
  [[ "$(printf '%s' "$out" | json_get running)" == "true" ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1
}

gate_4() {
  local out id
  out="$(run_json create --image alpine --name m1g4 --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt same -- sleep 600)" || return 1
  must "$out" || return 1
  [[ "$(printf '%s' "$out" | json_get duplicate)" == "false" ]] || return 1
  out="$(run_json launch --id "$id" --epoch 1 --attempt same -- sleep 600)" || return 1
  must "$out" || return 1
  [[ "$(printf '%s' "$out" | json_get duplicate)" == "true" ]] || return 1
  local sleeps
  sleeps="$(docker top "$id" | grep -c '[s]leep' || true)"
  [[ "$sleeps" == "1" ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1
}

gate_5() {
  local out id
  out="$(run_json create --image alpine --name m1g5a --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  AIC_FAILPOINT=after_launch_send "$driver" launch --id "$id" --epoch 1 --attempt crashsend -- sleep 600 >/tmp/m1g5a.json
  local rc=$?
  [[ "$rc" == "99" ]] || return 1
  sleep 0.3
  local sleeps
  sleeps="$(docker top "$id" | grep -c '[s]leep' || true)"
  [[ "$sleeps" == "1" ]] || return 1
  out="$(run_json inspect --id "$id" --epoch 1 --attempt crashsend)" || return 1
  [[ "$(printf '%s' "$out" | json_get phase)" == *RUNNING* || "$(printf '%s' "$out" | json_get phase)" == *ACCEPTED* ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1

  out="$(run_json create --image alpine --name m1g5b --launcher "$fail_launcher" --failpoint after_spawn_before_started)" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt crashpid1 -- sleep 600)" || true
  sleep 0.5
  out="$(run_json state --id "$id" 2>/dev/null || true)"
  if [[ "$(printf '%s' "$out" | json_get running)" == "true" ]]; then
    return 1
  fi
  # A new launcher instance is not evidence the attempt can be launched again.
  echo "gate5 launcher restart left the attempt unknown; no second launch was sent"
  run_json rm --id "$id" >/dev/null || true
}

gate_6() {
  local out id
  out="$(run_json create --image alpine --name m1g6a --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt ignoreterm -- sh -c 'trap "" TERM; sleep 600')" || return 1
  must "$out" || return 1
  out="$(run_json cancel --id "$id" --epoch 1 --attempt ignoreterm --grace 300)" || return 1
  must "$out" || return 1
  [[ "$(printf '%s' "$out" | json_get group_empty)" == "true" ]] || return 1
  [[ "$(printf '%s' "$out" | json_get term_signal)" == "9" ]] || return 1
  if docker top "$id" | grep -q sleep; then
    return 1
  fi
  run_json rm --id "$id" >/dev/null || return 1

  out="$(run_json create --image alpine --name m1g6b --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt escape -- sh -c 'setsid sleep 600 & wait')" || return 1
  must "$out" || return 1
  out="$(run_json cancel --id "$id" --epoch 1 --attempt escape --grace 300)" || return 1
  must "$out" || return 1
  local escaped
  escaped="$(printf '%s' "$out" | json_get escaped_pids)"
  [[ "$escaped" != "0" && -n "$escaped" ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1

  # A job that exits on its own is also terminal while an escaped process still
  # holds its output pipe, and the escaped process is reported.
  out="$(run_json create --image alpine --name m1g6c --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt leftover -- sh -c 'setsid sleep 600 & sleep 1; exit 0')" || return 1
  must "$out" || return 1
  sleep 3
  out="$(run_json inspect --id "$id" --epoch 1 --attempt leftover)" || return 1
  [[ "$(printf '%s' "$out" | json_get phase)" == "ATTEMPT_PHASE_EXITED" ]] || return 1
  escaped="$(printf '%s' "$out" | json_get escaped_pids)"
  [[ "$escaped" != "0" && -n "$escaped" ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1
}

gate_7() {
  local out id code
  out="$(run_json create --image alpine --name m1g7a --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt nouser --uid 65534 --gid 65534 -- sh -c 'ls -l /proc/self/fd > /tmp/fds 2>/dev/null || exit 3
while read -r line; do
  case $line in
    *" 0 -> "*|*" 1 -> "*|*" 2 -> "*|*"cannot read link"*|total*) continue ;;
    *" -> "*) exit 2 ;;
  esac
done < /tmp/fds
readlink /proc/1/fd/0 >/dev/null 2>&1 && exit 0
readlink /proc/1/fd/1 >/dev/null 2>&1 && exit 0
echo x >/proc/1/fd/0
e1=$?
echo x >/proc/1/fd/1
e2=$?
[ "$e1" -ne 0 ] && [ "$e2" -ne 0 ] || exit 0
exit 1')" || true
  for _ in $(seq 1 50); do
    out="$(run_json inspect --id "$id" --epoch 1 --attempt nouser)" || return 1
    [[ "$(printf '%s' "$out" | json_get phase)" == *EXITED* ]] && break
    sleep 0.1
  done
  [[ "$(printf '%s' "$out" | json_get phase)" == *EXITED* ]] || return 1
  code="$(printf '%s' "$out" | json_get exit_code)"
  [[ -n "$code" && "$code" != "0" && "$code" != "2" ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1

  out="$(run_json create --image alpine --name m1g7b --launcher "$launcher" --cap-drop SYS_PTRACE)" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt noroot --uid 0 --gid 0 -- sh -c 'ls -l /proc/self/fd > /tmp/fds 2>/dev/null || exit 3
while read -r line; do
  case $line in
    *" 0 -> "*|*" 1 -> "*|*" 2 -> "*|*"cannot read link"*|total*) continue ;;
    *" -> "*) exit 2 ;;
  esac
done < /tmp/fds
readlink /proc/1/fd/0 >/dev/null 2>&1 && exit 0
readlink /proc/1/fd/1 >/dev/null 2>&1 && exit 0
echo x >/proc/1/fd/0
e1=$?
echo x >/proc/1/fd/1
e2=$?
[ "$e1" -ne 0 ] && [ "$e2" -ne 0 ] || exit 0
exit 1')" || true
  for _ in $(seq 1 50); do
    out="$(run_json inspect --id "$id" --epoch 1 --attempt noroot)" || return 1
    [[ "$(printf '%s' "$out" | json_get phase)" == *EXITED* ]] && break
    sleep 0.1
  done
  [[ "$(printf '%s' "$out" | json_get phase)" == *EXITED* ]] || return 1
  code="$(printf '%s' "$out" | json_get exit_code)"
  [[ -n "$code" && "$code" != "0" ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1
}

gate_8() {
  local out id start end
  out="$(run_json create --image alpine --name m1g8 --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt yes1 --log-max 4096 -- yes)" || return 1
  must "$out" || return 1
  start=$(date +%s)
  out="$(run_json cancel --id "$id" --epoch 1 --attempt yes1 --grace 200)" || return 1
  end=$(date +%s)
  must "$out" || return 1
  [[ $((end - start)) -le 5 ]] || return 1
  local hostpid rss
  hostpid="$(docker inspect -f '{{.State.Pid}}' "$id")"
  if [[ "$hostpid" != "0" && -r /proc/$hostpid/status ]]; then
    rss="$(awk '/VmRSS/ {print $2}' /proc/$hostpid/status)"
    [[ "$rss" -lt 65536 ]] || return 1
  fi
  local log_bytes
  log_bytes="$(docker exec "$id" wc -c /run/aic-launcher/yes1.log | awk '{print $1}')"
  [[ "$log_bytes" -le 4096 ]] || return 1
  run_json rm --id "$id" >/dev/null || return 1
}

gate_9() {
  local out id
  out="$(run_json create --image alpine --name m1g9 --launcher "$launcher")" || return 1
  id="$(printf '%s' "$out" | json_get container_id)"
  out="$(run_json launch --id "$id" --epoch 1 --attempt dockerdie -- sleep 600)" || return 1
  must "$out" || return 1
  systemctl restart docker
  sleep 2
  out="$(run_json state --id "$id" 2>/dev/null || true)"
  local running second err
  running="$(printf '%s' "$out" | json_get running)"
  second="$(run_json launch --id "$id" --epoch 1 --attempt dockerdie -- sleep 600)" || true
  err="$(printf '%s' "$second" | json_get error)"
  if [[ "$running" == "true" ]]; then
    local sleeps
    sleeps="$(docker top "$id" | grep -c '[s]leep' || true)"
    [[ "$sleeps" -le 1 ]] || return 1
    if [[ -z "$err" ]]; then
      [[ "$(printf '%s' "$second" | json_get duplicate)" == "true" ]] || return 1
    fi
    echo "gate9 container still running; second launch did not add a process"
  else
    [[ "$err" == *attempt\ unknown* ]] || return 1
    echo "gate9 container is not running after docker restart; second launch was refused"
  fi
  run_json rm --id "$id" >/dev/null || true
}

run_gate() {
  local name="$1"
  shift
  if "$@"; then
    echo "PASS ${name}"
  else
    echo "FAIL ${name}"
  fi
  cleanup
}

echo "NOTRUN gate5-intent-write needs the M2 journal"
echo "NOTRUN gate5-completion-record needs the M2 journal"
run_gate gate1-bootstrap gate_1
run_gate gate2-detach-reattach gate_2
run_gate gate3-input-lifetime gate_3
run_gate gate4-dedup gate_4
run_gate gate5-crash-windows gate_5
run_gate gate6-cancellation gate_6
run_gate gate7-channel-isolation gate_7
run_gate gate8-backpressure gate_8
run_gate gate9-docker-restart gate_9
echo "DAEMON_JSON_BEGIN"
cat /etc/docker/daemon.json 2>/dev/null || true
echo "DAEMON_JSON_END"
