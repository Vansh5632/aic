#!/usr/bin/env bash
# Show one internal project network.
# Run this as root on the lab VM. The policy file has to be root-owned,
# and nftables is not applied on the development host.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
if [[ "$(hostname)" != "aic-lab" || "$(id -u)" != "0" ]]; then
  echo "demo: run as root on the lab VM" >&2
  exit 1
fi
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
CGO_ENABLED=0 go build -o "$tmp/aic-fw" ./cmd/aic-fw
export AIC_FIREWALL_HELPER="$tmp/aic-fw"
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
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17446 --ca-dir "$tmp/ca" \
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
ws="$(aic workspace create lab --idempotency-key demo-m7-ws | awk '{print $1}')"
proj="$(aic project create app --workspace "$ws" --idempotency-key demo-m7-proj | awk '{print $1}')"
echo "demo: internal network"
aic network create --project "$proj" --name "demo-m7-$$" --profile INTERNAL --idempotency-key demo-m7-net
