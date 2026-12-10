#!/usr/bin/env bash
# Show a weighted start and a quota-backed data resource.
# The daemon creates systemd slices and, when the quotas are set, calls quotactl.
# Run this on the lab VM. The development host is the wrong place for those effects.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
tmp="$(mktemp -d)"
mkdir -m 0700 "$tmp/storage" "$tmp/import" "$tmp/ca"
pid=""
socket="$tmp/aic.sock"
db="$tmp/aic.db"

cleanup() {
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT

echo "demo: build"
CGO_ENABLED=1 go build -o "$tmp/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$tmp/aic" ./cmd/aic
# shellcheck disable=SC1091
source "$root/lab/pool-args.sh"

echo "demo: start aicd"
"$tmp/aicd" \
  --socket "$socket" --db "$db" --migrations "$root/migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid "$(id -u)" --job-gid "$(id -g)" \
  --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17444 --ca-dir "$tmp/ca" \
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
ws="$(aic workspace create lab --idempotency-key demo-m6-ws | awk '{print $1}')"
light="$(aic project create light --workspace "$ws" --idempotency-key demo-m6-light | awk '{print $1}')"
heavy="$(aic project create heavy --workspace "$ws" --idempotency-key demo-m6-heavy | awk '{print $1}')"
aic project budget "$heavy" --weight 2
aic env create web --project "$light" --idempotency-key demo-m6-env >/dev/null
echo "demo: data resource with a byte and inode quota"
aic storage create --project "$light" --kind DATA --bytes 1048576 --inodes 1000 --idempotency-key demo-m6-data
echo "demo: admission class before the environment is configured"
aic env status web --project "$light"
