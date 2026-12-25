#!/usr/bin/env bash
# Project container identity and CHANGE_OWNER. Requires a daemon with userns-remap enabled.
# Binaries and migrations/ sit next to this script.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"
aicd="${M5B_AICD:-$dir/aicd}"
aic="${M5B_AIC:-$dir/aic}"
launcher="${M5B_LAUNCHER:-$dir/aic-launcher}"
sidecar="${M5B_SIDECAR:-$dir/aic-sidecar}"
migrations="${M5B_MIGRATIONS:-$dir/migrations}"
image="${M5B_IMAGE:-alpine:latest}"
sidecar_image="${M5B_SIDECAR_IMAGE:-debian:bookworm-slim}"
fails=0
pid=""
socket=""
db=""
proj=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

if ! docker info >/dev/null 2>&1; then
  echo "FAIL docker is not available"
  echo "failures=1"
  exit 1
fi
remap="$(docker info --format '{{json .SecurityOptions}}' 2>/dev/null || true)"
if [[ "$remap" != *userns* ]]; then
  echo "FAIL docker userns-remap is not enabled"
  echo "failures=1"
  exit 1
fi
for bin in "$aicd" "$aic" "$launcher" "$sidecar"; do
  if [[ ! -x "$bin" ]]; then
    echo "FAIL missing $bin"
    echo "failures=1"
    exit 1
  fi
done
subuid="$(awk -F: '$1=="dockremap" {print $2}' /etc/subuid)"
subgid="$(awk -F: '$1=="dockremap" {print $2}' /etc/subgid)"
if [[ -z "$subuid" || -z "$subgid" ]]; then
  echo "FAIL dockremap is not in /etc/subuid and /etc/subgid"
  echo "failures=1"
  exit 1
fi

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

tmp="$(mktemp -d)"
socket="$tmp/aic.sock"
db="$tmp/aic.db"
storage="$tmp/storage"
import="$tmp/import"
ca="$tmp/ca"
mkdir -m 0700 "$storage" "$import" "$ca"
"$aicd" \
  --socket "$socket" --db "$db" --migrations "$migrations" \
  --launcher "$launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7462 --ca-dir "$ca" \
  --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" \
  >/tmp/aic-m5b-identity.log 2>&1 &
pid="$!"
ready=0
for _ in $(seq 1 50); do
  if [[ -S "$socket" ]]; then
    ready=1
    break
  fi
  if ! kill -0 "$pid" 2>/dev/null; then
    break
  fi
  sleep 0.1
done
if [[ "$ready" != 1 ]]; then
  fail "aicd did not listen with dockremap"
  echo "failures=$fails"
  exit 1
fi
pass "aicd started with --remap-user dockremap"

cli() { "$aic" --socket "$socket" "$@"; }
ws="$(cli workspace create lab --idempotency-key m5b-ws | awk '{print $1}')"
proj="$(cli project create demo --workspace "$ws" --idempotency-key m5b-proj | awk '{print $1}')"
ids="$(python3 - "$db" "$proj" <<'PY'
import sqlite3, sys
row = sqlite3.connect(sys.argv[1]).execute("select project_uid, project_gid from projects where id=?", (sys.argv[2],)).fetchone()
print("" if row is None else f"{row[0]} {row[1]}")
PY
)"
if [[ "$ids" == "1 1" ]]; then
  pass "first project received container uid 1 and gid 1"
else
  fail "project identity: ${ids:-missing}"
fi

env_id="$(cli env create web --project "$proj" --idempotency-key m5b-env | awk '{print $1}')"
res="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5b-data)"
res_id="$(echo "$res" | awk '{print $1}')"
res_gen="$(echo "$res" | awk '{print $4}')"
if ! cli env bind "$env_id" --project "$proj" --resource "$res_id" --target /data --mode EXCLUSIVE_RW --generation "$res_gen" --idempotency-key m5b-bind >/dev/null \
  || ! cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m5b-config >/dev/null \
  || ! cli env start web --project "$proj" --idempotency-key m5b-start >/dev/null; then
  fail "environment start was rejected"
fi
running=0
for _ in $(seq 1 90); do
  if [[ "$(cli env status web --project "$proj" 2>/dev/null | awk 'NR==1 {print $4}')" == "RUNNING" ]]; then
    running=1
    break
  fi
  sleep 0.5
done
if [[ "$running" == 1 ]]; then
  pass "environment reached RUNNING under dockremap"
else
  fail "environment did not reach RUNNING under dockremap"
fi
job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m5b-id -- sh -c 'id -u; id -g' | awk 'NR==1 {print $1}')"
status=""
for _ in $(seq 1 60); do
  status="$(cli job get "$job" 2>/dev/null | awk '{print $2}')"
  if [[ "$status" == "SUCCEEDED" || "$status" == "FAILED" ]]; then
    break
  fi
  sleep 0.5
done
logs="$(cli job logs "$job" 2>/dev/null || true)"
uid_line="$(printf '%s\n' "$logs" | awk 'NF {print; exit}')"
gid_line="$(printf '%s\n' "$logs" | awk 'NF {c++; if (c==2) {print; exit}}')"
if [[ "$status" == "SUCCEEDED" && "$uid_line" == "1" && "$gid_line" == "1" ]]; then
  pass "job ran as the project container uid and gid"
else
  fail "job identity status=${status:-missing} logs=$(printf %q "$logs")"
fi

if cli storage chown "$res_id" --project "$proj" --generation "$res_gen" --idempotency-key m5b-chown-live >/tmp/aic-m5b-chown.err 2>&1; then
  fail "chown was accepted while the resource was mounted"
else
  pass "chown was refused while the resource was mounted"
fi
if cli env delete web --project "$proj" --idempotency-key m5b-delete >/dev/null; then
  gone=0
  for _ in $(seq 1 90); do
    pair="$(python3 - "$db" "$env_id" <<'PY'
import sqlite3, sys
row = sqlite3.connect(sys.argv[1]).execute(
    "select desired_state, observed_state from environments where id=?", (sys.argv[2],)).fetchone()
print("" if row is None else f"{row[0]} {row[1]}")
PY
)"
    if [[ "$pair" == "DELETED ABSENT" ]]; then
      gone=1
      break
    fi
    sleep 0.5
  done
  if [[ "$gone" == 1 ]]; then
    pass "environment delete reached ABSENT"
  else
    fail "environment did not reach ABSENT (${pair:-missing})"
  fi
else
  fail "environment delete was rejected"
fi
fresh="$(cli storage get "$res_id" | awk '{print $4}')"
if cli storage chown "$res_id" --project "$proj" --generation "$fresh" --idempotency-key m5b-chown-free >/dev/null; then
  owner="$(stat -c '%u %g' "$storage/resources/$res_id/payload")"
  want="$((subuid + 1)) $((subgid + 1))"
  if [[ "$owner" == "$want" ]]; then
    pass "chown set the host owner from the subordinate range"
  else
    fail "payload owner $owner, want $want"
  fi
else
  fail "chown was refused after detach"
fi

echo "failures=$fails"
[[ "$fails" == 0 ]]
