#!/usr/bin/env bash
# BR-07 source half. Build a platform with data, Git state, and a sidecar
# certificate, then export it. The host copies the bundle off this VM.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
chmod 0755 "$dir" "$dir/aic-gateway" "$dir/aic" "$dir/aicd" "$dir/aic-fw" "$dir/aic-launcher" "$dir/aic-sidecar" 2>/dev/null || true
aicd="$dir/aicd"
aic="$dir/aic"
fw="$dir/aic-fw"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
migrations="$dir/migrations"
image="${M9_IMAGE:-debian:bookworm-slim}"
export AIC_FIREWALL_HELPER="$fw"
export AIC_FIREWALL_DIR="${AIC_FIREWALL_DIR:-/var/lib/aic/fw}"

fails=0
pid=""
socket=""
db=""
storage=""
import=""
ca=""
gw_sock=""
export_root=""
bundle=/var/tmp/aic-br07-bundle

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

sql() {
  python3 -c 'import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
rows=con.execute(sys.argv[2]).fetchall()
for row in rows:
    print("\t".join("" if col is None else str(col) for col in row))' "$1" "$2"
}

stop_daemon() {
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

cleanup() {
  stop_daemon
  docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true
}
trap cleanup EXIT

if [[ "$(hostname)" != "aic-lab" ]]; then
  fail "BR-07 this host is not the lab VM"
  echo "m9 br07 prepare: ${fails} failed"
  exit 1
fi
if [[ "$(id -u)" != "0" ]]; then
  fail "BR-07 the firewall helper requires root"
  echo "m9 br07 prepare: ${fails} failed"
  exit 1
fi

# shellcheck disable=SC1091
source "$dir/pool-args.sh"

rm -rf /var/lib/aic/br07 "$bundle" /var/tmp/aic-br07-exports
install -d -m 0700 /var/lib/aic/br07/storage /var/lib/aic/br07/import /var/lib/aic/br07/ca
install -d -m 0700 /var/tmp/aic-br07-exports
storage=/var/lib/aic/br07/storage
import=/var/lib/aic/br07/import
ca=/var/lib/aic/br07/ca
db=/var/lib/aic/br07/aic.db
export_root=/var/tmp/aic-br07-exports
socket=/var/lib/aic/br07/aic.sock
gw_sock=/var/lib/aic/br07/gateway.sock
rm -f "$db" "$db-wal" "$db-shm" "$socket" "$gw_sock"

if ! docker image inspect "$image" >/dev/null 2>&1; then
  docker pull "$image" >/tmp/aic-br07-pull.log 2>&1 || true
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "BR-07 image $image is not on this VM"
  echo "m9 br07 prepare: ${fails} failed"
  exit 1
fi

install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true
docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true
docker network ls --format '{{.Name}}' | grep -E '^(aicbr|br07-net|aic-control)' | xargs -r docker network rm >/dev/null 2>&1 || true

remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
fi

start_daemon() {
  rm -f "$socket" "$gw_sock"
  unset AIC_FAILPOINT
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17449 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --export-root "$export_root" --git-clone-timeout 60s \
    "${remap[@]}" "${AIC_POOL_ARGS[@]}" --gateway-socket "$gw_sock" \
    >/tmp/aic-br07-daemon.log 2>&1 &
  pid="$!"
  local ready=0
  for _ in $(seq 1 150); do
    if ! kill -0 "$pid" 2>/dev/null; then
      break
    fi
    if "$aic" --socket "$socket" version >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 0.1
  done
  [[ "$ready" == "1" ]]
}

cli() { "$aic" --socket "$socket" "$@"; }

wait_env() {
  local id="$1"
  local want="$2"
  local observed=""
  for _ in $(seq 1 45); do
    observed="$(cli env get "$id" | awk '{print $4}')"
    [[ "$observed" == "$want" ]] && return 0
    sleep 1
  done
  return 1
}

if ! start_daemon; then
  fail "BR-07 source daemon did not start"
  cat /tmp/aic-br07-daemon.log >&2 || true
  echo "m9 br07 prepare: ${fails} failed"
  exit 1
fi

ws="$(cli workspace create br07 --idempotency-key br07-ws | awk '{print $1}')"
proj="$(cli project create app --workspace "$ws" --idempotency-key br07-proj | awk '{print $1}')"
env_row="$(cli env create web --project "$proj" --idempotency-key br07-env)"
env_id="$(echo "$env_row" | awk '{print $1}')"
cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key br07-config >/dev/null
data="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key br07-data | awk '{print $1}')"
data_gen="$(cli storage get "$data" | awk '{print $4}')"
payload="$storage/resources/$data/payload"
echo hello-br07 > "$payload/hello.txt"
mkdir -p "$payload/repo"
git -C "$payload/repo" init >/dev/null
git -C "$payload/repo" config user.email br07@example.test
git -C "$payload/repo" config user.name br07
echo one > "$payload/repo/tracked.txt"
git -C "$payload/repo" add tracked.txt
git -C "$payload/repo" commit -m one >/dev/null
echo two > "$payload/repo/tracked.txt"
echo local > "$payload/repo/untracked.txt"
hello_sha="$(sha256sum "$payload/hello.txt" | awk '{print $1}')"
git_head="$(git -C "$payload/repo" rev-parse HEAD)"
git_porcelain="$(git -C "$payload/repo" status --porcelain)"
if ! cli storage chown "$data" --project "$proj" --generation "$data_gen" --idempotency-key br07-chown >/dev/null; then
  fail "BR-07 source payload chown failed"
fi
data_gen="$(cli storage get "$data" | awk '{print $4}')"

net="$(cli network create --project "$proj" --name br07-net --profile INTERNAL --idempotency-key br07-net | awk '{print $1}')"
ready=0
for _ in $(seq 1 30); do
  state="$(cli network inspect "$net" | awk '{print $3}')"
  if [[ "$state" == "READY" ]]; then
    ready=1
    break
  fi
  sleep 1
done
if [[ "$ready" != "1" ]]; then
  fail "BR-07 source network did not become READY"
fi
if ! cli network bind --project "$proj" --env "$env_id" --network "$net" --role PRIVATE >/dev/null; then
  fail "BR-07 source network bind failed"
fi
if ! cli env bind "$env_id" --project "$proj" --resource "$data" --target /data --mode EXCLUSIVE_RW --generation "$data_gen" --idempotency-key br07-bind >/dev/null; then
  fail "BR-07 source storage bind failed"
fi

if ! cli env start web --project "$proj" --idempotency-key br07-start >/tmp/aic-br07-start.txt 2>&1 || ! wait_env "$env_id" RUNNING; then
  fail "BR-07 source environment did not start"
  cat /tmp/aic-br07-start.txt >&2 || true
  cat /tmp/aic-br07-daemon.log >&2 || true
fi

runtime="$(sql "$db" "SELECT id FROM runtime_instances WHERE environment_id = '$env_id' ORDER BY generation DESC LIMIT 1")"
generation="$(sql "$db" "SELECT generation FROM runtime_instances WHERE environment_id = '$env_id' ORDER BY generation DESC LIMIT 1")"
if [[ -z "$runtime" || ! -f "$ca/runtimes/$runtime/client.crt" ]]; then
  fail "BR-07 source sidecar certificate was not issued"
fi
source_uuid="$(tr -d '[:space:]' </sys/class/dmi/id/product_uuid 2>/dev/null | tr 'A-F' 'a-f' || true)"
if [[ ! "$source_uuid" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]]; then
  fail "BR-07 source product UUID was not readable"
  source_uuid=""
fi

cli env stop web --project "$proj" --idempotency-key br07-stop >/dev/null
if ! wait_env "$env_id" STOPPED; then
  fail "BR-07 source environment did not stop"
fi

export_from="$(date +%s.%N)"
if cli backup create clean >/tmp/aic-br07-export.txt 2>&1; then
  echo "m9 br07 export_seconds $(python3 -c 'import sys,time; print("%.2f" % (time.time()-float(sys.argv[1])))' "$export_from")"
  pass "BR-07 source export became AVAILABLE"
else
  fail "BR-07 source export failed"
  cat /tmp/aic-br07-export.txt >&2 || true
fi

export_sha="$(sha256sum "$export_root/clean/resources/$data/payload/hello.txt" | awk '{print $1}')"
if [[ "$hello_sha" != "$export_sha" ]]; then
  fail "BR-07 export checksum did not match the source payload"
fi

stop_daemon
install -d -m 0700 "$bundle/old-certs"
cp -a "$export_root/clean" "$bundle/export"
cp -a "$ca/runtimes/$runtime/." "$bundle/old-certs/"
cat > "$bundle/meta.env" <<EOF
PROJ=$proj
ENV_ID=$env_id
DATA=$data
HELLO_SHA=$hello_sha
GIT_HEAD=$git_head
OLD_RUNTIME=$runtime
OLD_GEN=$generation
SOURCE_PRODUCT_UUID=$source_uuid
EOF
printf '%s\n' "$git_porcelain" > "$bundle/git.porcelain"
chmod -R a+rX "$bundle"
if [[ -f "$bundle/export/manifest.json" && -f "$bundle/old-certs/client.crt" && -f "$bundle/meta.env" && -n "$source_uuid" ]]; then
  pass "BR-07 export and old sidecar certificate are ready to leave the VM"
else
  fail "BR-07 bundle is incomplete"
fi

echo "m9 br07 data_bytes $(du -sb "$bundle/export" 2>/dev/null | awk '{print $1}')"
echo "m9 br07 file_count $(find "$bundle/export" -type f | wc -l)"
echo "m9 br07 prepare: ${fails} failed"
exit "$fails"
