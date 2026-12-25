#!/usr/bin/env bash
# Probe whether one environment can hardlink a file across two resource mounts.
# Either outcome is recorded, because ADR-0013 does not choose a refusal mechanism.
# A probe that could not run is a failure.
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
pid=""

stop_daemon() {
  if [[ -n "${pid:-}" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}
remove_containers() {
  if [[ -n "${db:-}" && -f "${db:-}" ]]; then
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

for bin in "$aicd" "$aic" "$launcher" "$sidecar"; do
  if [[ ! -x "$bin" ]]; then
    echo "FAIL hardlink probe did not run: missing $bin"
    exit 1
  fi
done
if ! docker info >/dev/null 2>&1; then
  echo "FAIL hardlink probe did not run: docker is not available"
  exit 1
fi

tmp="$(mktemp -d)"
socket="$tmp/aic.sock"
db="$tmp/aic.db"
storage="$tmp/storage"
import="$tmp/import"
ca="$tmp/ca"
mkdir -m 0700 "$storage" "$import" "$ca"
mkdir -p "$import/rw" "$import/ro"
echo rw > "$import/rw/a.txt"
echo ro > "$import/ro/a.txt"
"$aicd" \
  --socket "$socket" --db "$db" --migrations "$migrations" \
  --launcher "$launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7463 --ca-dir "$ca" \
  --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" \
  >/tmp/aic-m5-hardlink.log 2>&1 &
pid="$!"
for _ in $(seq 1 50); do
  [[ -S "$socket" ]] && break
  if ! kill -0 "$pid" 2>/dev/null; then
    echo "FAIL hardlink probe did not run: aicd exited"
    exit 1
  fi
  sleep 0.1
done
if [[ ! -S "$socket" ]]; then
  echo "FAIL hardlink probe did not run: aicd did not listen"
  exit 1
fi

cli() { "$aic" --socket "$socket" "$@"; }
ws="$(cli workspace create lab --idempotency-key m5h-ws | awk '{print $1}')"
proj="$(cli project create demo --workspace "$ws" --idempotency-key m5h-proj | awk '{print $1}')"
env_id="$(cli env create web --project "$proj" --idempotency-key m5h-env | awk '{print $1}')"
rw="$(cli storage create --project "$proj" --kind DATA --import "$import/rw" --bytes 67108864 --inodes 10000 --idempotency-key m5h-rw)"
ro="$(cli storage create --project "$proj" --kind DATA --import "$import/ro" --bytes 67108864 --inodes 10000 --idempotency-key m5h-ro)"
rw_id="$(echo "$rw" | awk '{print $1}')"
ro_id="$(echo "$ro" | awk '{print $1}')"
rw_gen="$(echo "$rw" | awk '{print $4}')"
ro_gen="$(echo "$ro" | awk '{print $4}')"
if ! cli env bind "$env_id" --project "$proj" --resource "$rw_id" --target /rw --mode EXCLUSIVE_RW --generation "$rw_gen" --idempotency-key m5h-bind-rw >/dev/null \
  || ! cli env bind "$env_id" --project "$proj" --resource "$ro_id" --target /ro --mode READ_ONLY --generation "$ro_gen" --idempotency-key m5h-bind-ro >/dev/null \
  || ! cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m5h-config >/dev/null \
  || ! cli env start web --project "$proj" --idempotency-key m5h-start >/dev/null; then
  echo "FAIL hardlink probe did not run: environment was not admitted"
  exit 1
fi
running=0
for _ in $(seq 1 90); do
  if [[ "$(cli env status web --project "$proj" 2>/dev/null | awk 'NR==1 {print $4}')" == "RUNNING" ]]; then
    running=1
    break
  fi
  sleep 0.5
done
if [[ "$running" != 1 ]]; then
  echo "FAIL hardlink probe did not run: environment did not reach RUNNING"
  exit 1
fi
job="$(cli job run --project "$proj" --env web --log-max-bytes 1024 --idempotency-key m5h-link -- sh -c 'touch /rw/own && ln /rw/own /rw/own2 && ln /ro/a.txt /rw/alias' | awk 'NR==1 {print $1}')"
status=""
for _ in $(seq 1 60); do
  status="$(cli job get "$job" 2>/dev/null | awk '{print $2}')"
  case "$status" in
    SUCCEEDED|FAILED) break ;;
  esac
  sleep 0.5
done
rw_ino="$(stat -c '%i' "$storage/resources/$rw_id/payload/alias" 2>/dev/null || true)"
ro_ino="$(stat -c '%i' "$storage/resources/$ro_id/payload/a.txt" 2>/dev/null || true)"
if [[ "$status" != "SUCCEEDED" && "$status" != "FAILED" ]]; then
  echo "FAIL hardlink probe job did not finish: ${status:-missing}"
  exit 1
fi
# Without this control, a job that could not write at all would look like a refusal.
if [[ ! -e "$storage/resources/$rw_id/payload/own2" ]]; then
  echo "FAIL hardlink probe could not link inside its own resource"
  exit 1
fi
if [[ "$status" == "SUCCEEDED" || -n "$rw_ino" ]]; then
  echo "FAIL a cross-resource hard link was created (inodes ${rw_ino:-none} and ${ro_ino:-none})"
  exit 1
fi
echo "PASS a cross-resource hard link was refused"
