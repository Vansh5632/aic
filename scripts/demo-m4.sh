#!/usr/bin/env bash
# Show one environment, its sidecar, and one job.
# The lab durations and sidecar limits are arguments. They are not defaults.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
tmp="$(mktemp -d)"
mkdir -m 0700 "$tmp/storage" "$tmp/import"
pid=""
socket="$tmp/aic.sock"
db="$tmp/aic.db"
image="${M4_IMAGE:-alpine:latest}"
sidecar_image="${M4_SIDECAR_IMAGE:-debian:bookworm-slim}"

cleanup() {
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  docker ps -aq --filter label=aic.project_id | xargs -r docker rm -f >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT

echo "demo: build"
CGO_ENABLED=1 go build -o "$tmp/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$tmp/aic" ./cmd/aic
CGO_ENABLED=0 go build -o "$tmp/aic-sidecar" ./cmd/aic-sidecar
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$tmp/aic-launcher"

# shellcheck disable=SC1091
source "$root/lab/pool-args.sh"

echo "demo: start aicd"
"$tmp/aicd" \
  --socket "$socket" --db "$db" --migrations "$root/migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$tmp/aic-sidecar" --sidecar-image "$sidecar_image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$tmp/ca" \
  --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s \
  --remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534 \
  "${AIC_POOL_ARGS[@]}" &
pid="$!"
for _ in $(seq 1 50); do
  [[ -S "$socket" ]] && break
  if ! kill -0 "$pid" 2>/dev/null; then
    echo "demo: aicd exited" >&2
    exit 1
  fi
  sleep 0.1
done

aic() { "$tmp/aic" --socket "$socket" "$@"; }
ws="$(aic workspace create lab --idempotency-key demo-ws | awk '{print $1}')"
proj="$(aic project create demo --workspace "$ws" --idempotency-key demo-proj | awk '{print $1}')"
aic env create web --project "$proj" --idempotency-key demo-env >/dev/null
aic env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key demo-config >/dev/null
aic env start web --project "$proj" --idempotency-key demo-start >/dev/null
observed=""
supervisor=""
for _ in $(seq 1 60); do
  status="$(aic env status web --project "$proj")"
  observed="$(printf '%s\n' "$status" | awk 'NR==1 {print $4}')"
  supervisor="$(printf '%s\n' "$status" | awk 'NR==2 {print $2}')"
  if [[ "$observed" == "RUNNING" && "$supervisor" == "connected" ]]; then
    break
  fi
  sleep 0.5
done
if [[ "$observed" != "RUNNING" || "$supervisor" != "connected" ]]; then
  echo "demo: environment stayed ${observed:-unknown} supervisor ${supervisor:-unknown}" >&2
  aic env status web --project "$proj" || true
  exit 1
fi
aic env status web --project "$proj"
job="$(aic job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key demo-echo -- echo hello-m4)"
state=""
for _ in $(seq 1 60); do
  state="$(aic job get "$job" | awk '{print $2}')"
  [[ "$state" == "SUCCEEDED" ]] && break
  sleep 0.5
done
if [[ "$state" != "SUCCEEDED" ]]; then
  echo "demo: job stayed ${state:-unknown}" >&2
  exit 1
fi
aic job logs "$job"
