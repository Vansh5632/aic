#!/usr/bin/env bash
# VG-03 allowed probe. Lab VM only.
# aicd runs in the configured cgroup, a verified HTTP service becomes READY,
# and a stale observation expires to UNKNOWN.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
unit=aic-m9b-probe.service

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
until_true() {
  local n=$(($1 * 2))
  shift
  while ((n-- > 0)); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
db = sqlite3.connect(sys.argv[1], timeout=5)
for row in db.execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))
db.commit()' "$db" "$1"
}

stop_daemon() {
  systemctl stop "$unit" >/dev/null 2>&1 || true
  systemctl reset-failed "$unit" >/dev/null 2>&1 || true
  systemctl stop aic-m9b-probe-other.service >/dev/null 2>&1 || true
  systemctl reset-failed aic-m9b-probe-other.service >/dev/null 2>&1 || true
}
packets() {
  nft list ruleset 2>/dev/null | python3 -c '
import sys
comment = sys.argv[1]
total = 0
for line in sys.stdin:
    if ("comment \"" + comment + "\"") not in line or "packets" not in line:
        continue
    parts = line.split()
    total += int(parts[parts.index("packets") + 1])
print(total)
' "$1"
}
trap 'stop_daemon; lab_reset' EXIT

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true
lab_ensure_probe_cgroup

place_in_probe_cgroup() {
  local pid="$1"
  local dest="/sys/fs/cgroup${PROBE_CGROUP}/cgroup.procs"
  [[ -n "$pid" && "$pid" != 0 ]] || return 1
  echo "$pid" >"$dest"
  grep -qx "0::${PROBE_CGROUP}" "/proc/$pid/cgroup"
}

start_daemon() {
  stop_daemon
  rm -f "$base/aic.sock"
  systemd-run --unit="${unit%.service}" --slice=platform-control.slice --collect \
    --property="StandardOutput=append:$base/aicd.log" \
    --property="StandardError=append:$base/aicd.log" \
    "$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
    --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17447 --ca-dir "$base/ca" \
    --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" >/dev/null
  local pid=""
  until_true 20 test -S "$base/aic.sock" || return 1
  pid="$(systemctl show -p MainPID --value "$unit")"
  place_in_probe_cgroup "$pid"
}

if [[ ! -x "$dir/m8-serve" ]]; then
  fail "VG-03 probe m8-serve is missing"
  echo "probe: $fails failed"
  exit 1
fi

if ! start_daemon; then
  fail "VG-03 probe aicd did not listen in the configured cgroup"
  cat "$base/aicd.log" >&2 || true
  echo "probe: $fails failed"
  exit 1
fi

ws="$(cli workspace create probe --idempotency-key probe-ws | awk '{print $1}')"
proj="$(cli project create probe --workspace "$ws" --idempotency-key probe-proj | awk '{print $1}')"
net="$(cli network create --project "$proj" --name lan --profile INTERNAL --idempotency-key probe-lan | awk '{print $1}')"
env_id="$(cli env create web --project "$proj" --idempotency-key probe-env | awk '{print $1}')"
cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key probe-cfg >/dev/null
cli network bind --project "$proj" --env "$env_id" --network "$net" --role SHARED >/dev/null
cli network service --project "$proj" --env "$env_id" --network "$net" --port 3000 --protocol tcp --path / --alias web --success-status 200 >/dev/null
cli env start web --project "$proj" --idempotency-key probe-start >/dev/null

observed() { [[ "$(cli env get "$env_id" 2>/dev/null | awk 'NR==1 {print $4}')" == RUNNING ]]; }
authorized() { [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]]; }
if ! until_true 90 observed || ! until_true 45 authorized; then
  fail "VG-03 probe the environment did not start"
  cat "$base/aicd.log" >&2 || true
  echo "probe: $fails failed"
  exit 1
fi

wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
docker cp "$dir/m8-serve" "$wid:/m8-serve"
docker exec -d "$wid" /m8-serve :3000

addr="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$env_id' ORDER BY rowid DESC LIMIT 1")"
if nft list ruleset 2>/dev/null | grep -q "socket cgroupv2" && nft list ruleset 2>/dev/null | grep -q "ip daddr ${addr} tcp dport 3000"; then
  pass "VG-03 the ruleset has a probe accept for the verified service"
else
  fail "VG-03 the ruleset has no probe accept for ${addr:-missing}:3000"
  nft list ruleset 2>/dev/null | grep -E 'cgroupv2|probe' >&2 || true
fi

ready() { [[ "$(sql "SELECT observation FROM service_endpoints")" == READY ]]; }
if until_true 40 ready; then
  pass "VG-03 an allowed probe reaches READY"
else
  fail "VG-03 observation stayed $(sql "SELECT observation FROM service_endpoints")"
  cat "$base/aicd.log" >&2 || true
  echo "probe: $fails failed"
  exit 1
fi

before_drop="$(packets probe_terminal)"
if systemd-run --unit=aic-m9b-probe-other --wait --collect --quiet \
  /usr/bin/timeout 2 /bin/bash -c "exec 3<>/dev/tcp/${addr}/3000"; then
  fail "VG-03 a request from another cgroup reached the service"
else
  pass "VG-03 a request from another cgroup is dropped"
fi
after_drop="$(packets probe_terminal)"
if [[ -n "$before_drop" && -n "$after_drop" && "$after_drop" -gt "$before_drop" ]]; then
  pass "VG-03 the probe terminal drop counted the foreign request"
else
  fail "VG-03 probe_terminal packets before=${before_drop:-missing} after=${after_drop:-missing}"
fi
if ready; then
  pass "VG-03 the foreign request left the observation READY"
else
  fail "VG-03 observation after the foreign request was $(sql "SELECT observation FROM service_endpoints")"
fi

stop_daemon
# Freshness is 30s in the lab fixture. Wait past that window while aicd is down.
sleep 32
if ! start_daemon; then
  fail "VG-03 probe aicd did not restart"
  cat "$base/aicd.log" >&2 || true
  echo "probe: $fails failed"
  exit 1
fi
obs=""
for _ in $(seq 1 10); do
  obs="$(sql "SELECT observation FROM service_endpoints")"
  [[ "$obs" == UNKNOWN ]] && break
  sleep 0.2
done
if [[ "$obs" == UNKNOWN ]]; then
  pass "VG-03 a stale observation is UNKNOWN after freshness"
else
  fail "VG-03 stale observation stayed ${obs:-missing}"
fi

echo "probe: $fails failed"
[[ "$fails" -eq 0 ]]
