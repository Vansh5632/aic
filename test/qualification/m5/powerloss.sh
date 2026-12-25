#!/usr/bin/env bash
# Guest half of a power-loss check. The host destroys the VM between setup and recover.
# Binaries and migrations/ sit next to this script. Run as root.
set -u

cmd="${1:-}"
dir="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$dir/lib.sh"
base="${M5_POWER_BASE:-/var/lib/aic/m5-power}"
aicd="$dir/aicd"
aic="$dir/aic"

if [[ "$(id -u)" != 0 ]]; then
  echo "FAIL power-loss gate must run as root"
  exit 1
fi

start_daemon() {
  if [[ -n "${pid:-}" ]] && kill -0 "$pid" 2>/dev/null; then
    return 0
  fi
  setsid "$aicd" \
    --socket "$base/aic.sock" --db "$base/aic.db" --migrations "$dir/migrations" \
    --launcher "$dir/aic-launcher" --job-uid 65534 --job-gid 65534 \
    --sidecar "$dir/aic-sidecar" --sidecar-image debian:bookworm-slim \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7449 --ca-dir "$base/ca" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" \
    >"$base/aicd.out" 2>&1 < /dev/null &
  pid="$!"
  echo "$pid" > "$base/aicd.pid"
  for _ in $(seq 1 50); do
    if [[ -S "$base/aic.sock" ]]; then
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

case "$cmd" in
setup)
  if [[ -f "$base/aicd.pid" ]]; then
    kill "$(cat "$base/aicd.pid")" 2>/dev/null || true
    sleep 0.2
  fi
  rm -rf "$base"
  mkdir -p "$base"
  mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
  mkdir -p "$base/import/src"
  dd if=/dev/urandom of="$base/import/src/blob" bs=1M count=512 conv=fsync status=none
  sha256sum "$base/import/src/blob" | awk '{print $1}' > "$base/source.sha"
  sync -f "$base/source.sha" "$base/import/src/blob"
  if ! start_daemon; then
    echo "FAIL aicd did not listen"
    cat "$base/aicd.out"
    exit 1
  fi
  ws="$("$aic" --socket "$base/aic.sock" workspace create lab --idempotency-key pw-ws | awk '{print $1}')"
  proj="$("$aic" --socket "$base/aic.sock" project create demo --workspace "$ws" --idempotency-key pw-proj | awk '{print $1}')"
  echo "$proj" > "$base/project"
  sync -f "$base/project"
  setsid "$aic" --socket "$base/aic.sock" storage create --project "$proj" --kind DATA --import "$base/import/src" --bytes 1073741824 --inodes 10000 --idempotency-key pw-res \
    >"$base/create.out" 2>"$base/create.err" < /dev/null &
  echo "$!" > "$base/create.pid"
  for _ in $(seq 1 100); do
    if compgen -G "$base/storage/staging/*" >/dev/null; then
      echo "PHASE copying"
      exit 0
    fi
    if [[ -s "$base/create.out" ]]; then
      echo "PHASE published-before-cut"
      cat "$base/create.out"
      exit 0
    fi
    sleep 0.1
  done
  echo "FAIL import did not reach staging"
  cat "$base/aicd.out" "$base/create.err"
  exit 1
  ;;
recover)
  for name in ca.crt ca.key server.crt server.key; do
    file="$base/ca/$name"
    if [[ -f "$file" && ! -s "$file" ]]; then
      echo "NOTE $name was empty after the power cut"
      mv "$file" "$file.torn"
    fi
  done
  if ! start_daemon; then
    echo "FAIL aicd did not listen after power loss"
    cat "$base/aicd.out"
    exit 1
  fi
  proj="$(cat "$base/project")"
  want="$(cat "$base/source.sha")"
  state=""
  res=""
  for _ in $(seq 1 240); do
    got="$("$aic" --socket "$base/aic.sock" storage list --project "$proj" 2>/dev/null || true)"
    res="$(awk 'NR==1 {print $1}' <<<"$got")"
    state="$(awk 'NR==1 {print $3}' <<<"$got")"
    if [[ "$state" == "READY" || "$state" == "RECOVERY_REQUIRED" || "$state" == "PROVISION_FAILED" ]]; then
      break
    fi
    sleep 0.5
  done
  echo "STATE $state"
  echo "RESOURCE $res"
  if [[ -z "$res" ]]; then
    echo "FAIL resource id was missing"
    cat "$base/aicd.out"
    exit 1
  fi
  if [[ -z "$want" || "$want" == "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" ]]; then
    echo "FAIL source checksum was not durable"
    exit 1
  fi
  payload="$base/storage/resources/$res/payload/blob"
  if [[ "$state" == "READY" ]]; then
    if [[ ! -s "$payload" ]]; then
      echo "FAIL READY resource has an empty payload"
      exit 1
    fi
    sum="$(sha256sum "$payload" | awk '{print $1}')"
    if [[ "$sum" != "$want" ]]; then
      echo "FAIL payload checksum drifted"
      exit 1
    fi
    echo "PASS power loss resumed the import and the payload checksum matches"
  elif [[ "$state" == "RECOVERY_REQUIRED" ]]; then
    if [[ -f "$payload" && ! -s "$payload" ]]; then
      echo "FAIL recovery replaced the payload with an empty file"
      exit 1
    fi
    echo "PASS power loss left the same resource RECOVERY_REQUIRED"
  else
    echo "FAIL resource state $state"
    cat "$base/aicd.out"
    exit 1
  fi
  rows="$(python3 - "$base/aic.db" <<'PY'
import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute("select count(*) from storage_resources").fetchone()[0])
PY
)"
  if [[ "$rows" == 1 ]]; then
    echo "PASS the resource id was not replaced"
  else
    echo "FAIL storage_resources rows=$rows"
    exit 1
  fi
  ;;
*)
  echo "usage: powerloss.sh setup|recover" >&2
  exit 2
  ;;
esac
