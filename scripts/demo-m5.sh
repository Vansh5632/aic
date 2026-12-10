#!/usr/bin/env bash
# Create a data resource, import a directory, bind it, and delete it after unbind.
# Mount verification needs a running environment and is covered by the qualification gates.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
tmp="$(mktemp -d)"
mkdir -m 0700 "$tmp/storage" "$tmp/import" "$tmp/src"
echo 'hello' > "$tmp/src/hello.txt"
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
env_id="$(aic env create web --project "$proj" --idempotency-key demo-env | awk '{print $1}')"

echo "demo: empty data resource"
data="$(aic storage create --project "$proj" --kind DATA --bytes 1073741824 --inodes 100000 --idempotency-key demo-data)"
echo "$data"
data_id="$(echo "$data" | awk '{print $1}')"
data_gen="$(echo "$data" | awk '{print $4}')"

echo "demo: import"
cp -a "$tmp/src/." "$tmp/import/src"
imported="$(aic storage create --project "$proj" --kind SOURCE_TREE --import "$tmp/import/src" --bytes 1073741824 --inodes 100000 --idempotency-key demo-import)"
echo "$imported"
import_id="$(echo "$imported" | awk '{print $1}')"
import_gen="$(echo "$imported" | awk '{print $4}')"
if [[ ! -f "$tmp/storage/resources/$import_id/payload/hello.txt" ]]; then
  echo "demo: imported file missing" >&2
  exit 1
fi

echo "demo: bind"
binding="$(aic env bind "$env_id" --project "$proj" --resource "$import_id" --target /work --mode READ_ONLY --generation "$import_gen" --idempotency-key demo-bind)"
echo "$binding"
binding_id="$(echo "$binding" | awk '{print $1}')"
binding_gen="$(echo "$binding" | awk '{print $5}')"
aic env bindings "$env_id" --project "$proj"

echo "demo: unbind keeps the reservation until detach"
aic env unbind "$binding_id" --project "$proj" --generation "$binding_gen" --idempotency-key demo-unbind
if aic storage delete "$import_id" --project "$proj" --generation "$import_gen" --discard-local-history --idempotency-key demo-delete-bound; then
  echo "demo: delete succeeded while the binding was still reserved" >&2
  exit 1
fi

echo "demo: delete the unbound data resource"
aic storage delete "$data_id" --project "$proj" --generation "$data_gen" --idempotency-key demo-delete-data
echo "demo: storage happy path finished"
