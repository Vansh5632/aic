#!/usr/bin/env bash
# BR-07 restore half. Run as root on a newly provisioned lab VM.
# The export and the old sidecar certificate arrive in the bundle.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
chmod 0755 "$dir" "$dir/aic-gateway" "$dir/aic" "$dir/aicd" "$dir/aic-fw" "$dir/aic-launcher" "$dir/aic-sidecar" "$dir/m4-claim" 2>/dev/null || true
aicd="$dir/aicd"
aic="$dir/aic"
fw="$dir/aic-fw"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
claim="$dir/m4-claim"
migrations="$dir/migrations"
image="${M9_IMAGE:-debian:bookworm-slim}"
export AIC_FIREWALL_HELPER="$fw"
export AIC_FIREWALL_DIR="${AIC_FIREWALL_DIR:-/var/lib/aic/fw}"

fails=0
pid=""
socket=/var/lib/aic/aic.sock
db=/var/lib/aic/aic.db
storage=/var/lib/aic/storage
import=/var/lib/aic/import
ca=/var/lib/aic/ca
gw_sock=/var/lib/aic/gateway.sock
bundle="${M9_BR07_BUNDLE:-/var/tmp/aic-br07-bundle}"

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
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi
if [[ "$(id -u)" != "0" ]]; then
  fail "BR-07 the firewall helper requires root"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi
if [[ ! -f "$bundle/meta.env" || ! -f "$bundle/export/manifest.json" || ! -f "$bundle/old-certs/client.crt" ]]; then
  fail "BR-07 bundle is missing"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi

# shellcheck disable=SC1091
source "$bundle/meta.env"
# shellcheck disable=SC1091
source "$dir/pool-args.sh"

restore_uuid="$(tr -d '[:space:]' </sys/class/dmi/id/product_uuid 2>/dev/null | tr 'A-F' 'a-f' || true)"
if [[ ! "${SOURCE_PRODUCT_UUID:-}" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]]; then
  fail "BR-07 source product UUID is missing from the bundle"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi
if [[ ! "$restore_uuid" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]]; then
  fail "BR-07 restore product UUID was not readable"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi
if [[ "$restore_uuid" == "$SOURCE_PRODUCT_UUID" ]]; then
  fail "BR-07 restore target is the source installation"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi

if ! getent group aic-gateway >/dev/null; then
  groupadd --system aic-gateway
fi
if ! id aic-gateway >/dev/null 2>&1; then
  useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
fi

if ! docker image inspect "$image" >/dev/null 2>&1; then
  docker pull "$image" >/tmp/aic-br07-pull.log 2>&1 || true
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "BR-07 image $image is not on this VM"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi

install -d -m 0700 /var/lib/aic/fw
if [[ -f "$dir/boot.nft" ]]; then
  install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
fi
nft -f /var/lib/aic/fw/boot.nft || true

if [[ -e "$db" || -e "$ca/ca.crt" ]]; then
  fail "BR-07 restore target is not a clean installation"
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi
install -d -m 0700 "$storage" "$import" "$ca"
rm -f "$socket" "$gw_sock"

remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
fi

restore_from="$(date +%s.%N)"
if ! "$aicd" restore \
  --from "$bundle/export" --db "$db" --migrations "$migrations" \
  --storage-root "$storage" --ca-dir "$ca" --socket "$socket" \
  "${remap[@]}" >/tmp/aic-br07-restore.txt 2>&1; then
  fail "BR-07 restore onto the clean installation failed"
  cat /tmp/aic-br07-restore.txt >&2 || true
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi
echo "m9 br07 restore_seconds $(python3 -c 'import sys,time; print("%.2f" % (time.time()-float(sys.argv[1])))' "$restore_from")"
pass "BR-07 restore published onto the clean installation"

got="$storage/resources/$DATA/payload"
got_sha="$(sha256sum "$got/hello.txt" 2>/dev/null | awk '{print $1}')"
got_head="$(git -c safe.directory="$got/repo" -C "$got/repo" rev-parse HEAD 2>/dev/null || true)"
got_porcelain="$(git -c safe.directory="$got/repo" -C "$got/repo" status --porcelain 2>/dev/null || true)"
want_porcelain="$(cat "$bundle/git.porcelain")"
if [[ "$got_sha" == "$HELLO_SHA" && "$got_head" == "$GIT_HEAD" && "$got_porcelain" == "$want_porcelain" ]]; then
  pass "BR-07 checksums and Git state match"
else
  fail "BR-07 checksum or Git state differed sha=${got_sha:-missing} head=${got_head:-missing}"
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
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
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

control_endpoint() {
  local gateway
  gateway="$(docker network inspect aic-control --format '{{(index .IPAM.Config 0).Gateway}}' 2>/dev/null || true)"
  if [[ -z "$gateway" || "$gateway" == "<no value>" ]]; then
    return 1
  fi
  printf '%s:17449\n' "$gateway"
}

if ! start_daemon; then
  fail "BR-07 restored daemon did not start"
  cat /tmp/aic-br07-daemon.log >&2 || true
  echo "m9 br07 restore: ${fails} failed"
  exit 1
fi

desired="$(cli env get "$ENV_ID" | awk '{print $3}')"
observed="$(cli env get "$ENV_ID" | awk '{print $4}')"
running="$(docker ps -q --filter "label=aic.environment_id=$ENV_ID" | wc -l)"
if [[ "$desired" == "STOPPED" && ( "$observed" == "STOPPED" || "$observed" == "ABSENT" ) && "$running" -eq 0 ]]; then
  pass "BR-07 every restored environment is stopped"
else
  fail "BR-07 environment desired=${desired:-missing} observed=${observed:-missing} running=$running"
fi

if ! cli env start web --project "$PROJ" --idempotency-key br07-restore-start >/tmp/aic-br07-start.txt 2>&1 || ! wait_env "$ENV_ID" RUNNING; then
  fail "BR-07 restored environment did not start"
  cat /tmp/aic-br07-start.txt >&2 || true
  cat /tmp/aic-br07-daemon.log >&2 || true
else
  new_runtime="$(sql "$db" "SELECT id FROM runtime_instances WHERE environment_id = '$ENV_ID' ORDER BY generation DESC LIMIT 1")"
  endpoint="$(control_endpoint || true)"
  if [[ -z "$endpoint" ]]; then
    fail "BR-07 control network gateway was not found"
  else
    # Both probes trust the new authority, so only the server can refuse.
    # The new certificate is the control for the same path. A client-side
    # error is not a rejection, and any result other than accepted is not a pass.
    control="$("$claim" --endpoint "$endpoint" --certs "$ca/runtimes/$new_runtime" --tls-probe-ca "$ca/ca.crt" 2>/tmp/aic-br07-control.err || true)"
    result="$("$claim" --endpoint "$endpoint" --certs "$bundle/old-certs" --tls-probe-ca "$ca/ca.crt" 2>/tmp/aic-br07-claim.err || true)"
    if [[ "$control" != "accepted" ]]; then
      fail "BR-07 the new sidecar certificate was not accepted: ${control:-$(cat /tmp/aic-br07-control.err)}"
    elif [[ "$result" == rejected:* ]]; then
      pass "BR-07 the server refused the old sidecar certificate (${result}) and accepted the new one"
    else
      fail "BR-07 old sidecar certificate verdict: ${result:-$(cat /tmp/aic-br07-claim.err)}"
    fi
  fi
  job="$(cli job run --project "$PROJ" --env web --idempotency-key br07-read --log-max-bytes 4096 -- cat /data/hello.txt | awk '{print $1}')"
  status=""
  # Launch waits until the attachment is AUTHORIZED. That check runs on the
  # lab reconcile period of 30 seconds.
  for _ in $(seq 1 90); do
    status="$(cli job get "$job" | awk '{print $2}')"
    [[ "$status" == "SUCCEEDED" || "$status" == "FAILED" || "$status" == "CANCELED" ]] && break
    sleep 1
  done
  if [[ "$status" == "SUCCEEDED" ]] && cli job logs "$job" | grep -q hello-br07; then
    pass "BR-07 the environment started and read its data"
  else
    fail "BR-07 restored job status ${status:-missing}"
    cli job logs "$job" >&2 || true
  fi
fi

echo "m9 br07 restore: ${fails} failed"
exit "$fails"
