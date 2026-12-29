#!/usr/bin/env bash
# M5a gates that can run against a local aicd. User-namespace and clean-install restore are not in this script.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"
aicd="${M5_AICD:-$dir/aicd}"
aic="${M5_AIC:-$dir/aic}"
migrations="${M5_MIGRATIONS:-$dir/migrations}"
fails=0
pid=""
socket=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

stop_daemon() {
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    pid=""
  fi
}
trap stop_daemon EXIT

tmp="$(mktemp -d)"
mkdir -m 0700 "$tmp/storage" "$tmp/import" "$tmp/src"
echo hello > "$tmp/src/hello.txt"
socket="$tmp/aic.sock"

"$aicd" \
  --socket "$socket" --db "$tmp/aic.db" --migrations "$migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$tmp/ca" \
  --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" &
pid="$!"
ready=0
for _ in $(seq 1 50); do
  if [[ -S "$socket" ]]; then
    ready=1
    break
  fi
  if ! kill -0 "$pid" 2>/dev/null; then
    break
  fi
  sleep 0.1
done
if [[ "$ready" != 1 ]]; then
  fail "aicd did not listen"
  echo "failures=$fails"
  exit 1
fi
pass "aicd started with the storage flags"

cli() { "$aic" --socket "$socket" "$@"; }
ws="$(cli workspace create lab --idempotency-key m5-ws | awk '{print $1}')"
proj="$(cli project create demo --workspace "$ws" --idempotency-key m5-proj | awk '{print $1}')"
env_id="$(cli env create web --project "$proj" --idempotency-key m5-env | awk '{print $1}')"

data="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5-data)"
data_id="$(echo "$data" | awk '{print $1}')"
data_gen="$(echo "$data" | awk '{print $4}')"
if [[ "$(echo "$data" | awk '{print $3}')" == "READY" ]]; then
  pass "empty data resource is READY"
else
  fail "empty data resource: $data"
fi

cp -a "$tmp/src/." "$tmp/import/tree"
imported="$(cli storage create --project "$proj" --kind SOURCE_TREE --import "$tmp/import/tree" --bytes 67108864 --inodes 10000 --idempotency-key m5-import)"
import_id="$(echo "$imported" | awk '{print $1}')"
import_gen="$(echo "$imported" | awk '{print $4}')"
if [[ -f "$tmp/storage/resources/$import_id/payload/hello.txt" && -f "$tmp/storage/resources/$import_id/identity.marker" ]]; then
  pass "import published a payload and an identity marker"
else
  fail "import did not publish"
fi

if cli env bind "$env_id" --project "$proj" --resource "$import_id" --target /proc --mode READ_ONLY --generation "$import_gen" --idempotency-key m5-reserved >/dev/null 2>&1; then
  fail "reserved mount target was accepted"
else
  pass "reserved mount target was rejected"
fi

binding="$(cli env bind "$env_id" --project "$proj" --resource "$import_id" --target /work --mode READ_ONLY --generation "$import_gen" --idempotency-key m5-bind)"
binding_id="$(echo "$binding" | awk '{print $1}')"
binding_gen="$(echo "$binding" | awk '{print $5}')"
if cli storage delete "$import_id" --project "$proj" --generation "$import_gen" --discard-local-history --idempotency-key m5-delete-bound >/dev/null 2>&1; then
  fail "delete succeeded while a binding existed"
else
  pass "delete refused while a binding existed"
fi

revoking="$(cli env unbind "$binding_id" --project "$proj" --generation "$binding_gen" --idempotency-key m5-unbind)"
if [[ "$(echo "$revoking" | awk '{print $4}')" == "REVOKING" ]]; then
  pass "unbind keeps the reservation"
else
  fail "unbind state: $revoking"
fi

purged="$(cli storage delete "$data_id" --project "$proj" --generation "$data_gen" --idempotency-key m5-delete-data)"
if [[ "$(echo "$purged" | awk '{print $3}')" == "PURGED" ]]; then
  pass "unbound data resource was purged"
else
  fail "delete data: $purged"
fi

repo="$tmp/import/origin"
mkdir -p "$repo"
git -C "$repo" init -q
git -C "$repo" config user.email aic@example.com
git -C "$repo" config user.name aic
echo a > "$repo/a.txt"
git -C "$repo" add a.txt
git -C "$repo" commit -q -m a
git daemon --reuseaddr --export-all --base-path="$tmp/import" --port=19418 --listen="$lab_git_host" "$tmp/import" >/tmp/aic-m5-git.log 2>&1 &
git_pid="$!"
sleep 0.3
cloned="$(cli storage create --project "$proj" --kind SOURCE_TREE --git "git://$lab_git_host:19418/origin" --bytes 67108864 --inodes 10000 --idempotency-key m5-clone 2>/tmp/aic-m5-clone.err || true)"
kill "$git_pid" 2>/dev/null || true
wait "$git_pid" 2>/dev/null || true
if [[ "$(echo "$cloned" | awk '{print $3}')" == "READY" && -f "$tmp/storage/resources/$(echo "$cloned" | awk '{print $1}')/payload/a.txt" ]]; then
  pass "anonymous git clone published a payload"
else
  fail "git clone: ${cloned:-$(tr '\n' ' ' < /tmp/aic-m5-clone.err)}"
fi

if [[ -d /var/lib/aic && "$(findmnt -no FSTYPE /var/lib/aic 2>/dev/null || true)" == "xfs" ]] && sudo -n true 2>/dev/null; then
  qroot="/var/lib/aic/m5-quota-$$"
  sudo rm -rf "$qroot"
  sudo mkdir -p "$qroot/storage" "$qroot/import"
  sudo chown -R "$(id -u):$(id -g)" "$qroot"
  chmod 700 "$qroot/storage" "$qroot/import"
  dd if=/dev/zero of="$qroot/import/big" bs=1M count=8 status=none
  stop_daemon
  socket="$tmp/quota.sock"
  "$aicd" \
    --socket "$socket" --db "$tmp/quota.db" --migrations "$migrations" \
    --launcher "$tmp/aic-launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7444 --ca-dir "$tmp/ca2" \
    --storage-root "$qroot/storage" --import-root "$qroot/import" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" >/tmp/aic-m5-quota-daemon.log 2>&1 &
  pid="$!"
  for _ in $(seq 1 50); do
    [[ -S "$socket" ]] && break
    sleep 0.1
  done
  qws="$(cli workspace create lab --idempotency-key m5q-ws | awk '{print $1}')"
  qproj="$(cli project create demo --workspace "$qws" --idempotency-key m5q-proj | awk '{print $1}')"
  if cli storage create --project "$qproj" --kind SOURCE_TREE --import "$qroot/import" --bytes 4194304 --inodes 10000 --idempotency-key m5q-import >/tmp/aic-m5-quota.out 2>&1; then
    fail "import succeeded after the project quota was exhausted"
  elif grep -qiE 'no space left|quota exceeded' /tmp/aic-m5-quota.out \
    && [[ "$(cli storage list --project "$qproj" | awk '{print $3}')" == "PROVISION_FAILED" ]]; then
    qid="$(cli storage list --project "$qproj" | awk '{print $1}')"
    qresv="$(python3 -c 'import sqlite3,sys; row=sqlite3.connect(sys.argv[1]).execute("select state from storage_quota_reservations where resource_id=?", (sys.argv[2],)).fetchone(); print(row[0] if row else "")' "$tmp/quota.db" "$qid")"
    qstaging="$(find "$qroot/storage/staging" -mindepth 1 -print -quit 2>/dev/null || true)"
    if [[ "$qresv" == "RELEASED" && -z "$qstaging" ]]; then
      pass "import failed when the XFS project quota was exhausted"
    else
      fail "quota exhaustion left reservation '${qresv:-absent}' staging '${qstaging:-none}'"
    fi
  else
    fail "import failed for another reason: $(tr '\n' ' ' < /tmp/aic-m5-quota.out)"
  fi
  stop_daemon
  sudo rm -rf "$qroot"

  iroot="/var/lib/aic/m5-inherit-$$"
  sudo rm -rf "$iroot"
  sudo mkdir -p "$iroot/storage" "$iroot/import"
  sudo chown -R "$(id -u):$(id -g)" "$iroot"
  chmod 700 "$iroot/storage" "$iroot/import"
  projname="aicm5i$$"
  printf '%s:%s\n' "78" "$iroot/storage" | sudo tee -a /etc/projects >/dev/null
  printf '%s:78\n' "$projname" | sudo tee -a /etc/projid >/dev/null
  if sudo xfs_quota -x -c "project -s $projname" /var/lib/aic; then
    socket="$tmp/inherit.sock"
    "$aicd" \
      --socket "$socket" --db "$tmp/inherit.db" --migrations "$migrations" \
      --launcher "$tmp/aic-launcher" \
      --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 \
      --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7447 --ca-dir "$tmp/ca5" \
      --storage-root "$iroot/storage" --import-root "$iroot/import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" >/tmp/aic-m5-inherit-daemon.log 2>&1 &
    pid="$!"
    for _ in $(seq 1 50); do
      [[ -S "$socket" ]] && break
      sleep 0.1
    done
    iws="$(cli workspace create lab --idempotency-key m5i-ws | awk '{print $1}')"
    iproj="$(cli project create demo --workspace "$iws" --idempotency-key m5i-proj | awk '{print $1}')"
    if cli storage create --project "$iproj" --kind DATA --bytes 4194304 --inodes 10000 --idempotency-key m5i-data >/tmp/aic-m5-inherit.out 2>&1; then
      fail "quota create succeeded on a storage root that inherits a project id"
    elif grep -q 'inherits XFS project id 78' /tmp/aic-m5-inherit.out; then
      pass "storage root with an inherited project id was refused"
    else
      fail "inherited storage root refused for another reason: $(tr '\n' ' ' < /tmp/aic-m5-inherit.out)"
    fi
    stop_daemon
  else
    fail "xfs_quota project inherit setup failed"
  fi
  sudo rm -rf "$iroot"
else
  echo "note: out-of-space was not produced; this host has no XFS project quota on the temporary storage root"
fi

stop_daemon
socket="$tmp/crash.sock"
db="$tmp/crash.db"
AIC_FAILPOINT=after_storage_intent_commit "$aicd" \
  --socket "$socket" --db "$db" --migrations "$migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7445 --ca-dir "$tmp/ca3" \
  --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >/tmp/aic-m5-crash.log 2>&1 &
pid="$!"
for _ in $(seq 1 50); do
  [[ -S "$socket" ]] && break
  sleep 0.1
done
cws="$(cli workspace create lab --idempotency-key m5c-ws | awk '{print $1}')"
cproj="$(cli project create demo --workspace "$cws" --idempotency-key m5c-proj | awk '{print $1}')"
if cli storage create --project "$cproj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5c-data >/tmp/aic-m5-crash-create.out 2>&1; then
  fail "create succeeded while the intent failpoint was set"
elif [[ "$(cli storage list --project "$cproj" | awk '{print $3}')" == "PROVISIONING" ]]; then
  pass "create stopped after the storage intent was committed"
else
  fail "create left no storage intent: $(tr '\n' ' ' < /tmp/aic-m5-crash-create.out)"
fi
stop_daemon
"$aicd" \
  --socket "$socket" --db "$db" --migrations "$migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7445 --ca-dir "$tmp/ca3" \
  --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >/tmp/aic-m5-crash2.log 2>&1 &
pid="$!"
for _ in $(seq 1 50); do
  [[ -S "$socket" ]] && break
  sleep 0.1
done
recovered=""
for _ in $(seq 1 20); do
  recovered="$(cli storage list --project "$cproj" | awk '$3=="READY"{print}')"
  [[ -n "$recovered" ]] && break
  sleep 0.3
done
if [[ -n "$recovered" ]]; then
  pass "restart reconciled the storage create"
else
  fail "restart did not reconcile the storage create"
fi
stop_daemon
socket="$tmp/sync.sock"
AIC_FAILPOINT=fsync_error "$aicd" \
  --socket "$socket" --db "$tmp/sync.db" --migrations "$migrations" \
  --launcher "$tmp/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$tmp/aic-sidecar" --sidecar-image debian:bookworm-slim \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7446 --ca-dir "$tmp/ca4" \
  --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >/tmp/aic-m5-sync.log 2>&1 &
pid="$!"
for _ in $(seq 1 50); do
  [[ -S "$socket" ]] && break
  sleep 0.1
done
sws="$(cli workspace create lab --idempotency-key m5s-ws | awk '{print $1}')"
sproj="$(cli project create demo --workspace "$sws" --idempotency-key m5s-proj | awk '{print $1}')"
if cli storage create --project "$sproj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key m5s-data >/tmp/aic-m5-sync-create.out 2>&1; then
  fail "create succeeded while fsync_error was set"
else
  listed="$(cli storage list --project "$sproj" | awk '{print $3}')"
  if [[ -z "$listed" || "$listed" == "READY" ]]; then
    fail "fsync_error resource state '${listed:-absent}': $(tr '\n' ' ' < /tmp/aic-m5-sync-create.out)"
  else
    pass "fsync_error prevented a READY resource"
  fi
fi
stop_daemon

echo "note: power-loss crashes were not run"
echo "note: clean-install restore belongs to M9 and was not run"
echo "note: userns-remap belongs to M5b and was not run"

echo "failures=$fails"
[[ "$fails" == 0 ]]
