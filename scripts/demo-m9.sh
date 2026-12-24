#!/usr/bin/env bash
# Show one quiesced export and an offline restore onto a second XFS tree.
# Run this as root on the lab VM. Storage stays on /var/lib/aic. The export
# goes to the ext4 root disk. The restore target is a loop-mounted XFS image.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
if [[ "$(hostname)" != "aic-lab" || "$(id -u)" != "0" ]]; then
  echo "demo: run as root on the lab VM" >&2
  exit 1
fi

tmp="$(mktemp -d)"
src_storage=/var/lib/aic/demo-m9-storage
src_import=/var/lib/aic/demo-m9-import
src_ca=/var/lib/aic/demo-m9-ca
src_db=/var/lib/aic/demo-m9.db
export_root=/var/tmp/demo-m9-exports
restore_img=/var/tmp/demo-m9-restore.img
restore_mnt=/mnt/demo-m9-restore
pid=""
socket="$tmp/aic.sock"
gw_sock="$tmp/gateway.sock"

cleanup() {
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true
  umount "$restore_mnt" >/dev/null 2>&1 || true
  rm -rf "$tmp" "$src_storage" "$src_import" "$src_ca" "$src_db" "$src_db-wal" "$src_db-shm" "$export_root" "$restore_img" "$restore_mnt"
}
trap cleanup EXIT

echo "demo: build"
CGO_ENABLED=1 go build -o "$tmp/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$tmp/aic" ./cmd/aic
CGO_ENABLED=0 go build -o "$tmp/aic-fw" ./cmd/aic-fw
CGO_ENABLED=0 go build -o "$tmp/aic-sidecar" ./cmd/aic-sidecar
CGO_ENABLED=0 go build -o "$tmp/aic-gateway" ./cmd/aic-gateway
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$tmp/aic-launcher"
export AIC_FIREWALL_HELPER="$tmp/aic-fw"
# shellcheck disable=SC1091
source "$root/lab/pool-args.sh"

install -d -m 0700 "$src_storage" "$src_import" "$src_ca" "$export_root"
remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
fi

echo "demo: start aicd"
"$tmp/aicd" \
  --socket "$socket" --db "$src_db" --migrations "$root/migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17449 --ca-dir "$src_ca" \
  --storage-root "$src_storage" --import-root "$src_import" --export-root "$export_root" --git-clone-timeout 60s \
  "${remap[@]}" "${AIC_POOL_ARGS[@]}" --gateway-socket "$gw_sock" &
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
ws="$(aic workspace create lab --idempotency-key demo-m9-ws | awk '{print $1}')"
proj="$(aic project create app --workspace "$ws" --idempotency-key demo-m9-proj | awk '{print $1}')"
res="$(aic storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key demo-m9-data | awk '{print $1}')"
echo "demo-m9" > "$src_storage/resources/$res/payload/hello.txt"
echo "demo: export"
aic backup create demo
kill "$pid" 2>/dev/null || true
wait "$pid" 2>/dev/null || true
pid=""
docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true

echo "demo: restore onto a second XFS tree"
dd if=/dev/zero of="$restore_img" bs=1M count=512 status=none
mkfs.xfs -f "$restore_img" >/dev/null
install -d -m 0755 "$restore_mnt"
mount -o loop,prjquota "$restore_img" "$restore_mnt"
install -d -m 0700 "$restore_mnt/storage" "$restore_mnt/ca"
"$tmp/aicd" restore \
  --from "$export_root/demo" --db "$restore_mnt/aic.db" --migrations "$root/migrations" \
  --storage-root "$restore_mnt/storage" --ca-dir "$restore_mnt/ca" --socket "$tmp/restore.sock" \
  "${remap[@]}"
echo "demo: restored payload"
cat "$restore_mnt/storage/resources/$res/payload/hello.txt"
