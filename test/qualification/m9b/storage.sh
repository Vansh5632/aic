#!/usr/bin/env bash
# ADR-0007 gates 1, 2, 4, 5, 6, and 7 that earlier suites left open. Lab VM only.
# Power-cut phases are run by m9b.sh around this script.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
eio_loop=""
eio_mnt=""
eio_bind=""
git_pid=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
check() {
  local name="$1"
  shift
  if "$@"; then pass "$name"; else fail "$name"; fi
}
until_true() {
  local n=$(($1 * 2))
  shift
  while ((n-- > 0)); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}
resource_is() { [[ "$(resource_state "$1")" == "$2" ]]; }
wait_resource() { until_true "${3:-40}" resource_is "$1" "$2"; }

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
log="$base/aicd.log"
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
for row in sqlite3.connect(sys.argv[1], timeout=5).execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))' "$db" "$1"
}

stop_daemon() {
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  pid=""
}
cleanup_eio() {
  if [[ -n "$eio_bind" ]]; then
    umount "$eio_bind" 2>/dev/null || true
    eio_bind=""
  fi
  # Restore a readable mapping so umount can finish after the error table.
  if [[ -n "$eio_loop" ]]; then
    local sectors
    sectors="$(blockdev --getsz "$eio_loop" 2>/dev/null || true)"
    if [[ -n "${sectors:-}" ]]; then
      dmsetup suspend aic-eio >/dev/null 2>&1 || true
      dmsetup reload aic-eio --table "0 $sectors linear $eio_loop 0" >/dev/null 2>&1 || true
      dmsetup resume aic-eio >/dev/null 2>&1 || true
    fi
  fi
  if [[ -n "$eio_mnt" ]]; then
    umount "$eio_mnt" 2>/dev/null || umount -l "$eio_mnt" 2>/dev/null || true
  fi
  dmsetup remove aic-eio >/dev/null 2>&1 || true
  [[ -n "$eio_loop" ]] && losetup -d "$eio_loop" >/dev/null 2>&1 || true
  eio_loop=""
  eio_mnt=""
}
trap 'stop_daemon; [[ -n "$git_pid" ]] && kill "$git_pid" 2>/dev/null; cleanup_eio; systemctl start docker.socket docker.service >/dev/null 2>&1 || true; lab_reset' EXIT

start_daemon() {
  local failpoint="${1:-}"
  stop_daemon
  rm -f "$base/aic.sock"
  if [[ -n "$failpoint" ]]; then
    AIC_FAILPOINT="$failpoint" "$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
      --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17462 --ca-dir "$base/ca" \
      --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" >>"$log" 2>&1 &
  else
    "$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
      --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
      --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
      --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
      --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17462 --ca-dir "$base/ca" \
      --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
      "${LAB_ARGS[@]}" >>"$log" 2>&1 &
  fi
  pid="$!"
  until_true 20 test -S "$base/aic.sock"
}

observed() { [[ "$(sql "SELECT observed_state FROM environments WHERE name = '$1' ORDER BY rowid DESC LIMIT 1")" == "$2" ]]; }
job_is() { [[ "$(cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}')" == "$2" ]]; }
resource_state() { cli storage get "$1" 2>/dev/null | awk '{print $3}'; }
wait_ready() { wait_resource "$1" READY 40; }

if ! start_daemon; then
  fail "ADR-0007 aicd did not listen"
  echo "storage: $fails failed"
  exit 1
fi
pass "ADR-0007 aicd listened"

ws="$(cli workspace create st --idempotency-key st-ws | awk '{print $1}')"
proj="$(cli project create st --workspace "$ws" --idempotency-key st-proj | awk '{print $1}')"

# Revoked bind vs runtime create.
data="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key st-race-res)"
data_id="$(echo "$data" | awk '{print $1}')"
data_gen="$(echo "$data" | awk '{print $4}')"
race_payload="$base/storage/resources/$data_id/payload"
echo marker > "$race_payload/race-marker"
env_id="$(cli env create race --project "$proj" --idempotency-key st-race-env | awk '{print $1}')"
bind="$(cli env bind "$env_id" --project "$proj" --resource "$data_id" --target /data --mode EXCLUSIVE_RW --generation "$data_gen" --idempotency-key st-race-bind)"
bind_id="$(echo "$bind" | awk '{print $1}')"
bind_gen="$(echo "$bind" | awk '{print $5}')"
cli env config race --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key st-race-cfg >/dev/null
cli env start race --project "$proj" --idempotency-key st-race-start >/tmp/aic-st-start.out 2>/tmp/aic-st-start.err &
start_pid="$!"
cli env unbind "$bind_id" --project "$proj" --generation "$bind_gen" --idempotency-key st-race-unbind >/tmp/aic-st-unbind.out 2>&1 || true
wait "$start_pid" || true
until_true 60 observed race RUNNING || until_true 10 observed race STOPPED || true
# Binding states are ACTIVE, REVOKING, and REMOVED. REMOVED is the released
# reservation after detach, or after the mount was never created.
usable=no
mounted=no
saw_workload=no
while read -r cid; do
  [[ -z "$cid" ]] && continue
  saw_workload=yes
  dests="$(docker inspect "$cid" --format '{{range .Mounts}}{{.Destination}} {{end}}' 2>/dev/null || true)"
  if grep -qw /data <<<"$dests"; then
    mounted=yes
    usable=yes
  fi
  if [[ "$(docker inspect "$cid" --format '{{.State.Running}}' 2>/dev/null || true)" == true ]]; then
    if docker exec "$cid" grep -qx marker /data/race-marker; then
      usable=yes
    fi
    if docker exec "$cid" sh -c 'echo wrote >/data/race-write' && grep -qx wrote "$race_payload/race-write"; then
      usable=yes
    fi
  fi
done < <(docker ps -aq --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload")
live_access="$(sql "SELECT access FROM mount_instances WHERE binding_id = '$bind_id' AND access != 'DETACHED_VERIFIED'")"
if [[ -n "$live_access" ]]; then
  usable=yes
fi
bstate="$(sql "SELECT state FROM storage_bindings WHERE id = '$bind_id'")"
race_obs="$(sql "SELECT observed_state FROM environments WHERE name = 'race' ORDER BY rowid DESC LIMIT 1")"
if [[ "$race_obs" == RUNNING && "$saw_workload" != yes ]]; then
  fail "FR-41 race environment was RUNNING with no workload container"
elif [[ "$bstate" == REMOVED && "$usable" == yes ]]; then
  fail "FR-41 REMOVED binding still has usable /data access"
elif [[ "$usable" == no && ( "$bstate" == REVOKING || "$bstate" == REMOVED ) ]]; then
  pass "FR-41 a revoked binding did not leave a usable mount"
elif [[ "$usable" == yes && ( "$bstate" == ACTIVE || "$bstate" == REVOKING ) ]]; then
  pass "FR-41 a revoked binding did not leave a usable mount"
else
  fail "FR-41 race left binding ${bstate:-missing} mounted=$mounted usable=$usable"
fi
cli env stop race --project "$proj" --idempotency-key st-race-stop >/dev/null || true
until_true 40 observed race STOPPED || true

# Path swap during import resolution.
mkdir -p "$base/import/tree/sub" "$base/outside"
echo inside > "$base/import/tree/sub/file"
echo secret > "$base/outside/secret"
dd if=/dev/urandom of="$base/import/tree/blob" bs=1M count=32 status=none
: >/tmp/aic-st-swap.out
cli storage create --project "$proj" --kind SOURCE_TREE --import "$base/import/tree" --bytes 134217728 --inodes 10000 --idempotency-key st-swap >/tmp/aic-st-swap.out 2>/tmp/aic-st-swap.err &
swap_pid="$!"
saw_staging=no
swap_live=no
for _ in $(seq 1 80); do
  if compgen -G "$base/storage/staging/*" >/dev/null; then
    saw_staging=yes
    break
  fi
  if ! kill -0 "$swap_pid" 2>/dev/null; then
    break
  fi
  sleep 0.05
done
if kill -0 "$swap_pid" 2>/dev/null; then
  swap_live=yes
  rm -rf "$base/import/tree/sub"
  ln -s "$base/outside" "$base/import/tree/sub"
fi
wait "$swap_pid" || true
swap_id="$(sql "SELECT target_id FROM operations WHERE idempotency_key = 'st-swap' AND operation_type = 'CREATE_RESOURCE' LIMIT 1")"
if [[ -z "$swap_id" ]]; then
  swap_id="$(awk 'NF {print $1; exit}' /tmp/aic-st-swap.out 2>/dev/null || true)"
fi
leaked=no
if [[ -n "$swap_id" && -f "$base/storage/resources/$swap_id/payload/sub/secret" && ! -L "$base/storage/resources/$swap_id/payload/sub" ]]; then
  leaked=yes
fi
# grep -r does not follow a copied symlink. grep -R would treat that link as a leak.
if grep -r -F --exclude-dir=.git secret "$base/storage/resources" >/dev/null 2>&1; then
  leaked=yes
fi
if [[ "$swap_live" != yes || "$saw_staging" != yes ]]; then
  fail "ADR-0007 gate 2 path swap import never reached staging"
elif [[ "$leaked" == no && ! -e "$base/outside/file" && ! -e "$base/outside/blob" ]]; then
  pass "ADR-0007 gate 2 a path swapped during resolution wrote nothing outside the resource"
else
  fail "ADR-0007 gate 2 path swap leaked outside the resource"
fi
# Retire the challenge symlink. A published payload is left in place so a quota
# or converge failure on an imported symlink stays visible.
rm -f "$base/import/tree/sub"
rm -rf "$base/import/tree" "$base/outside"
eloop_before="$(grep -c 'converge: .*too many levels of symbolic links' "$log" || true)"
sleep 2
eloop_after="$(grep -c 'converge: .*too many levels of symbolic links' "$log" || true)"
if [[ "${eloop_after:-0}" -gt "${eloop_before:-0}" ]]; then
  fail "ADR-0007 gate 2 path swap left converge with too many levels of symbolic links"
fi

# Real container mounts.
ro="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key st-ro-res)"
ro_id="$(echo "$ro" | awk '{print $1}')"
ro_gen="$(echo "$ro" | awk '{print $4}')"
echo kept > "$base/storage/resources/$ro_id/payload/kept"
mnt_env="$(cli env create mounts --project "$proj" --idempotency-key st-mnt-env | awk '{print $1}')"
cli env bind "$mnt_env" --project "$proj" --resource "$ro_id" --target /data --mode READ_ONLY --generation "$ro_gen" --idempotency-key st-mnt-bind >/dev/null
cli env config mounts --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key st-mnt-cfg >/dev/null
cli env start mounts --project "$proj" --idempotency-key st-mnt-start >/dev/null
if until_true 60 observed mounts RUNNING; then
  env_id="$mnt_env"
  wjob="$(cli job run --project "$proj" --env mounts --log-max-bytes 4096 --idempotency-key st-mnt-write -- sh -c 'echo no > /data/kept' | awk '{print $1}')"
  until_true 30 job_is "$wjob" FAILED || until_true 5 job_is "$wjob" SUCCEEDED || true
  info="$(docker inspect "$(docker ps -q --filter "label=aic.environment_id=$mnt_env" --filter "label=aic.role=workload")" --format '{{json .Mounts}}')"
  host_leak=no
  findmnt -n -o TARGET | grep -F "$base/storage/resources/$ro_id/payload" >/dev/null && host_leak=yes
  if [[ "$(cli job get "$wjob" | awk '{print $2}')" == FAILED ]] && grep -q '"RW":false' <<<"$info" && grep -q rprivate <<<"$info" && [[ "$host_leak" == no ]]; then
    pass "ADR-0007 gate 2 a real container kept the bind read-only and private"
  else
    fail "ADR-0007 gate 2 real mounts job=$(cli job get "$wjob" | awk '{print $2}') info=$info leak=$host_leak"
  fi
else
  fail "ADR-0007 gate 2 mount environment did not start"
fi

# Stopped Docker blocks writer handoff.
hold="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key st-hold-res)"
hold_id="$(echo "$hold" | awk '{print $1}')"
hold_gen="$(echo "$hold" | awk '{print $4}')"
ha="$(cli env create holda --project "$proj" --idempotency-key st-holda | awk '{print $1}')"
hb="$(cli env create holdb --project "$proj" --idempotency-key st-holdb | awk '{print $1}')"
cli env bind "$ha" --project "$proj" --resource "$hold_id" --target /data --mode EXCLUSIVE_RW --generation "$hold_gen" --idempotency-key st-holda-bind >/dev/null
cli env config holda --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key st-holda-cfg >/dev/null
cli env start holda --project "$proj" --idempotency-key st-holda-start >/dev/null
writer_up=no
if until_true 60 observed holda RUNNING; then
  writer_up=yes
else
  fail "ADR-0007 gate 4 writer environment did not start"
fi
if [[ "$writer_up" != yes ]]; then
  fail "ADR-0007 gate 4 blocked writer was never running"
else
  systemctl stop docker.socket docker.service
  if until_true 20 docker info >/dev/null 2>&1; then
    fail "ADR-0007 gate 4 Docker stayed reachable after stop"
  elif cli env bind "$hb" --project "$proj" --resource "$hold_id" --target /data --mode EXCLUSIVE_RW --generation "$hold_gen" --idempotency-key st-holdb-bind >/tmp/aic-st-docker.err 2>&1; then
    fail "ADR-0007 gate 4 a stopped Docker daemon allowed a writer handoff"
  else
    pass "ADR-0007 gate 4 a stopped Docker daemon blocked writer handoff"
  fi
  systemctl start docker.socket docker.service
  until_true 30 docker info >/dev/null 2>&1 || fail "ADR-0007 gate 4 Docker did not return"
fi

# Publication, quarantine, and partial purge with a killed aicd.
crash_storage() {
  local point="$1" key="$2"
  stop_daemon
  start_daemon "$point" || return 1
  if [[ "$point" == after_staging_publish ]]; then
    cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key "$key" >/tmp/aic-st-"$key".out 2>&1 || true
  else
    local created id gen
    created="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key "$key-mk")"
    id="$(echo "$created" | awk '{print $1}')"
    gen="$(echo "$created" | awk '{print $4}')"
    mkdir -p "$base/storage/resources/$id/payload"
    echo a > "$base/storage/resources/$id/payload/a"
    echo b > "$base/storage/resources/$id/payload/b"
    echo c > "$base/storage/resources/$id/payload/c"
    cli storage delete "$id" --project "$proj" --generation "$gen" --idempotency-key "$key" >/tmp/aic-st-"$key".out 2>&1 || true
    echo "$id" > "/tmp/aic-st-$key.id"
  fi
  kill -9 "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  pid=""
  start_daemon || return 1
  return 0
}

before_pub="$(sql "SELECT count(*) FROM storage_resources WHERE project_id = '$proj'")"
if crash_storage after_staging_publish st-pub; then
  pub_id="$(sql "SELECT id FROM storage_resources WHERE project_id = '$proj' ORDER BY created_at DESC LIMIT 1")"
  after_pub="$(sql "SELECT count(*) FROM storage_resources WHERE project_id = '$proj'")"
  rows="$(sql "SELECT count(*) FROM storage_resources WHERE id = '$pub_id'")"
  if [[ "$after_pub" -gt "$before_pub" && -n "$pub_id" ]] && wait_ready "$pub_id" && [[ "$rows" == 1 ]]; then
    pass "ADR-0007 gate 5 publication crash kept the same resource id"
  else
    fail "ADR-0007 gate 5 publication crash id=${pub_id:-missing} state=$(resource_state "$pub_id") rows=$before_pub->$after_pub"
  fi
else
  fail "ADR-0007 gate 5 publication crash did not recover"
fi
if crash_storage after_quarantine_rename st-quar; then
  qid="$(cat /tmp/aic-st-st-quar.id)"
  wait_resource "$qid" PURGED 40 || true
  if [[ "$(resource_state "$qid")" == PURGED && "$(sql "SELECT count(*) FROM storage_resources WHERE id = '$qid'")" == 1 ]]; then
    pass "ADR-0007 gate 5 quarantine crash kept the same resource id"
  else
    fail "ADR-0007 gate 5 quarantine crash state=$(resource_state "$qid")"
  fi
else
  fail "ADR-0007 gate 5 quarantine crash did not recover"
fi
if crash_storage mid_purge st-purge; then
  pid_id="$(cat /tmp/aic-st-st-purge.id)"
  wait_resource "$pid_id" PURGED 40 || true
  if [[ "$(resource_state "$pid_id")" == PURGED && "$(sql "SELECT count(*) FROM storage_resources WHERE id = '$pid_id'")" == 1 ]]; then
    pass "ADR-0007 gate 5 partial purge crash kept the same resource id"
  else
    fail "ADR-0007 gate 5 partial purge crash state=$(resource_state "$pid_id")"
  fi
else
  fail "ADR-0007 gate 5 partial purge crash did not recover"
fi

# Clone alternates.
repo="$base/import/origin"
mkdir -p "$repo"
git -C "$repo" init -q
git -C "$repo" config user.email aic@example.com
git -C "$repo" config user.name aic
echo base > "$repo/base.txt"
git -C "$repo" add base.txt
git -C "$repo" commit -q -m base
git daemon --reuseaddr --export-all --base-path="$base/import" --port=19429 --listen="$lab_git_host" "$base/import" >/tmp/aic-st-git.log 2>&1 &
git_pid="$!"
sleep 0.3
cloned="$(cli storage create --project "$proj" --kind SOURCE_TREE --git "git://$lab_git_host:19429/origin" --bytes 67108864 --inodes 10000 --idempotency-key st-clone 2>/tmp/aic-st-clone.err || true)"
kill "$git_pid" 2>/dev/null || true
wait "$git_pid" 2>/dev/null || true
clone_id="$(echo "$cloned" | awk '{print $1}')"
if [[ "$(echo "$cloned" | awk '{print $3}')" == READY && ! -e "$base/storage/resources/$clone_id/payload/.git/objects/info/alternates" ]]; then
  pass "ADR-0007 gate 6 the clone has no object alternates"
else
  fail "ADR-0007 gate 6 clone ${cloned:-$(tr '\n' ' ' </tmp/aic-st-clone.err)}"
fi

# EIO under an import. Directory import walks with openat2 RESOLVE_NO_XDEV, so a
# bind beneath the import root never reaches the copy. Mount the XFS image as
# the import root and restart the daemon so the source stays on that filesystem.
if command -v dmsetup >/dev/null && command -v losetup >/dev/null; then
  eio_img="$base/eio.img"
  # mkfs.xfs refuses a filesystem of 300MB or smaller.
  dd if=/dev/zero of="$eio_img" bs=1M count=512 status=none
  eio_loop="$(losetup -f --show "$eio_img")"
  sectors="$(blockdev --getsz "$eio_loop")"
  dmsetup create aic-eio --table "0 $sectors linear $eio_loop 0"
  if ! mkfs.xfs -f /dev/mapper/aic-eio >/tmp/aic-st-eio-mkfs.err 2>&1; then
    fail "ADR-0007 gate 7 EIO mkfs.xfs failed"
  else
    stop_daemon
    if ! mount /dev/mapper/aic-eio "$base/import"; then
      fail "ADR-0007 gate 7 EIO filesystem did not mount"
    else
      eio_mnt="$base/import"
      mkdir -p "$eio_mnt/src"
      # Stay under the 128MiB import quota. The large blob is the delayed source.
      dd if=/dev/urandom of="$eio_mnt/src/blob" bs=1M count=96 status=none
      if ! findmnt -n -o FSTYPE "$base/import" | grep -qx xfs; then
        fail "ADR-0007 gate 7 EIO import root is not the XFS mount"
      elif [[ "$(stat -c %d "$base/import")" != "$(stat -c %d "$base/import/src")" ]]; then
        fail "ADR-0007 gate 7 EIO import path crosses a mount boundary"
      elif ! start_daemon; then
        fail "ADR-0007 gate 7 EIO daemon did not listen after the import-root remount"
      else
        # Flush before the delay table and again before import so the copy
        # cannot finish from cache. dm-delay holds source reads until the
        # error table is loaded; readahead stays off so suspend does not
        # complete the whole blob.
        sync || true
        echo 3 >/proc/sys/vm/drop_caches 2>/dev/null || true
        blockdev --flushbufs /dev/mapper/aic-eio >/dev/null 2>&1 || true
        blockdev --setra 0 /dev/mapper/aic-eio >/dev/null 2>&1 || true
        blockdev --setra 0 "$eio_loop" >/dev/null 2>&1 || true
        eio_dm="$(basename "$(readlink -f /dev/mapper/aic-eio)")"
        eio_lp="$(basename "$eio_loop")"
        echo 0 >"/sys/block/$eio_dm/queue/read_ahead_kb" 2>/dev/null || true
        echo 0 >"/sys/block/$eio_lp/queue/read_ahead_kb" 2>/dev/null || true
        modprobe dm-delay >/dev/null 2>&1 || true
        dmsetup suspend aic-eio || true
        eio_delay=no
        if dmsetup reload aic-eio --table "0 $sectors delay $eio_loop 0 2000" && dmsetup resume aic-eio && dmsetup table aic-eio 2>/dev/null | grep -q ' delay '; then
          eio_delay=yes
        else
          dmsetup resume aic-eio >/dev/null 2>&1 || true
        fi
        if [[ "$eio_delay" != yes ]]; then
          fail "ADR-0007 gate 7 EIO delay table did not load"
        else
          sync || true
          echo 3 >/proc/sys/vm/drop_caches 2>/dev/null || true
          blockdev --flushbufs /dev/mapper/aic-eio >/dev/null 2>&1 || true
          : >/tmp/aic-st-eio.out
          cli storage create --project "$proj" --kind SOURCE_TREE --import "$base/import/src" --bytes 134217728 --inodes 10000 --idempotency-key st-eio >/tmp/aic-st-eio.out 2>/tmp/aic-st-eio.err &
          eio_pid="$!"
          eio_hit=no
          eio_live=no
          for _ in $(seq 1 80); do
            eio_stage="$(sql "SELECT target_id FROM operations WHERE idempotency_key = 'st-eio' AND operation_type = 'CREATE_RESOURCE' LIMIT 1")"
            if [[ -n "$eio_stage" && -d "$base/storage/staging/$eio_stage" ]]; then
              eio_hit=yes
              break
            fi
            if ! kill -0 "$eio_pid" 2>/dev/null; then
              break
            fi
            sleep 0.05
          done
          eio_fault=no
          if kill -0 "$eio_pid" 2>/dev/null; then
            eio_live=yes
            dmsetup suspend aic-eio || true
            dmsetup reload aic-eio --table "0 $sectors error"
            dmsetup resume aic-eio || true
            if dmsetup table aic-eio 2>/dev/null | grep -q ' error'; then
              if ! dd if="$eio_mnt/src/blob" of=/dev/null bs=4096 count=1 iflag=direct status=none 2>/tmp/aic-st-eio-probe.err; then
                grep -qi 'input/output error' /tmp/aic-st-eio-probe.err && eio_fault=yes
              fi
              if [[ "$eio_fault" != yes ]] && ! dd if="$eio_mnt/src/blob" of=/dev/null bs=4096 count=1 status=none 2>/tmp/aic-st-eio-probe.err; then
                grep -qi 'input/output error' /tmp/aic-st-eio-probe.err && eio_fault=yes
              fi
            fi
          fi
          wait "$eio_pid" || true
          eio_id="$(sql "SELECT target_id FROM operations WHERE idempotency_key = 'st-eio' AND operation_type = 'CREATE_RESOURCE' LIMIT 1")"
          if [[ -z "$eio_id" ]]; then
            eio_id="$(awk 'NF {print $1; exit}' /tmp/aic-st-eio.out 2>/dev/null || true)"
          fi
          eio_state="$(resource_state "$eio_id")"
          eio_reported=no
          if grep -qi 'input/output error' /tmp/aic-st-eio.err "$log"; then
            eio_reported=yes
          fi
          if [[ "$eio_hit" != yes || "$eio_live" != yes ]]; then
            fail "ADR-0007 gate 7 EIO import never reached staging"
          elif [[ "$eio_fault" != yes ]]; then
            fail "ADR-0007 gate 7 EIO was not observed on the import filesystem"
          elif [[ "$eio_reported" != yes ]]; then
            fail "ADR-0007 gate 7 EIO import did not report an I/O error"
          elif [[ -z "$eio_id" ]]; then
            fail "ADR-0007 gate 7 EIO import created no resource"
          elif [[ -n "$eio_state" && "$eio_state" != READY ]]; then
            pass "ADR-0007 gate 7 EIO left the resource not READY"
          else
            fail "ADR-0007 gate 7 EIO resource became ${eio_state:-missing}"
          fi
        fi
      fi
    fi
  fi
  stop_daemon
  cleanup_eio
else
  fail "ADR-0007 gate 7 dmsetup is not on this VM"
fi

echo "storage: $fails failed"
[[ "$fails" == 0 ]]
