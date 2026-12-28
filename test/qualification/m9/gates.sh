#!/usr/bin/env bash
# M9a checks for BR-01 to BR-06 and BR-08 to BR-10.
# BR-07 is not in this script. This script does not close the milestone by itself.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
chmod 0755 "$dir" "$dir/aic-gateway" "$dir/aic" "$dir/aicd" "$dir/aic-fw" "$dir/aic-launcher" "$dir/aic-sidecar" 2>/dev/null || true
aicd="$dir/aicd"
aic="$dir/aic"
fw="$dir/aic-fw"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
gateway_bin="$dir/aic-gateway"
migrations="$dir/migrations"
image="${M9_IMAGE:-debian:bookworm-slim}"
export AIC_FIREWALL_HELPER="$fw"
export AIC_FIREWALL_DIR="${AIC_FIREWALL_DIR:-/var/lib/aic/fw}"

fails=0
pid=""
gpid=""
socket=""
db=""
storage=""
import=""
ca=""
gw_sock=""
export_root=""
restore_mnt=/mnt/aic-m9-restore
restore_img=/var/tmp/aic-m9-restore.img

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
note() { echo "NOTE $*"; }

sql() {
  python3 -c 'import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
rows=con.execute(sys.argv[2]).fetchall()
for row in rows:
    print("\t".join("" if col is None else str(col) for col in row))' "$1" "$2"
}

stop_gateway() {
  if [[ -n "${gpid:-}" ]] && kill -0 "$gpid" 2>/dev/null; then
    kill "$gpid" 2>/dev/null || true
    wait "$gpid" 2>/dev/null || true
  fi
  gpid=""
}

stop_daemon() {
  stop_gateway
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

kill_daemon() {
  stop_gateway
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill -9 "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

cleanup() {
  stop_daemon
  docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker network ls --format '{{.Name}}' | grep -E '^(aicbr|m9-net|m9-other|br07-net|aic-control)' | xargs -r docker network rm >/dev/null 2>&1 || true
  "$fw" remove --inet-table "${FW_INET_TABLE:-aic_filter}" --bridge-table "${FW_BRIDGE_TABLE:-aic_guard}" >/dev/null 2>&1 || true
  ip link delete aicm9ovl >/dev/null 2>&1 || true
  umount "$restore_mnt" >/dev/null 2>&1 || true
  rm -f "$restore_img"
  rm -rf /var/lib/aic/m9 /var/tmp/aic-m9-exports /tmp/aic-m9-full "$restore_mnt"
}
trap cleanup EXIT

if [[ "$(hostname)" != "aic-lab" ]]; then
  fail "BR-01 this host is not the lab VM"
  echo "m9 gates: ${fails} failed"
  exit 1
fi
if [[ "$(id -u)" != "0" ]]; then
  fail "BR-01 the firewall helper requires root"
  echo "m9 gates: ${fails} failed"
  exit 1
fi

if ! getent group aic-gateway >/dev/null; then
  groupadd --system aic-gateway
fi
if ! id aic-gateway >/dev/null 2>&1; then
  useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
fi

# shellcheck disable=SC1091
source "$dir/pool-args.sh"

install -d -m 0700 /var/lib/aic/m9/storage /var/lib/aic/m9/import /var/lib/aic/m9/ca
install -d -m 0700 /var/tmp/aic-m9-exports
storage=/var/lib/aic/m9/storage
import=/var/lib/aic/m9/import
ca=/var/lib/aic/m9/ca
db=/var/lib/aic/m9/aic.db
export_root=/var/tmp/aic-m9-exports
socket=/var/lib/aic/m9/aic.sock
gw_sock=/var/lib/aic/m9/gateway.sock
rm -f "$db" "$db-wal" "$db-shm" "$socket" "$gw_sock"

if ! command -v setfattr >/dev/null || ! command -v getfattr >/dev/null; then
  apt-get install -y attr >/tmp/aic-m9-attr.log 2>&1 || true
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  docker pull "$image" >/tmp/aic-m9-pull.log 2>&1 || true
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "BR-01 image $image is not on this VM"
  echo "m9 gates: ${fails} failed"
  exit 1
fi

install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true
docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true
docker network ls --format '{{.Name}}' | grep -E '^(aicbr|m9-net|m9-other|br07-net|aic-control)' | xargs -r docker network rm >/dev/null 2>&1 || true

remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
fi

start_daemon() {
  local failpoint="${1:-}"
  local extra_pool="${2:-}"
  rm -f "$socket" "$gw_sock"
  if [[ -n "$failpoint" ]]; then
    export AIC_FAILPOINT="$failpoint"
  else
    unset AIC_FAILPOINT
  fi
  local pool_args=("${AIC_POOL_ARGS[@]}")
  if [[ -n "$extra_pool" ]]; then
    pool_args+=(--network-pool "$extra_pool")
  fi
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17449 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --export-root "$export_root" --git-clone-timeout 60s \
    "${remap[@]}" "${pool_args[@]}" --gateway-socket "$gw_sock" \
    >/tmp/aic-m9-daemon.log 2>&1 &
  pid="$!"
  local ready=0
  # The Unix socket exists before first start and RestoreNetworks finish.
  # A version call succeeds only after the daemon is serving.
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
  unset AIC_FAILPOINT
  [[ "$ready" == "1" ]]
}

start_gateway() {
  stop_gateway
  runuser -u aic-gateway -- "$gateway_bin" \
    --control-socket "$gw_sock" \
    --connect-timeout "$EXPOSURE_CONNECT_TIMEOUT" \
    --idle-timeout "$EXPOSURE_IDLE_TIMEOUT" \
    --buffer-bytes "$EXPOSURE_BUFFER_BYTES" >/tmp/aic-m9-gateway.log 2>&1 &
  gpid="$!"
  for _ in $(seq 1 50); do
    kill -0 "$gpid" 2>/dev/null || return 1
    [[ "$(sql "$db" "SELECT connected FROM gateway_sessions" 2>/dev/null)" == *1* ]] && return 0
    sleep 0.1
  done
  return 1
}

elapsed() {
  python3 -c 'import sys,time; print("%.2f" % (time.time()-float(sys.argv[1])))' "$1"
}

cli() { "$aic" --socket "$socket" "$@"; }

serving() {
  [[ -n "${pid:-}" ]] && kill -0 "$pid" 2>/dev/null && cli version >/dev/null 2>&1
}

wait_docker() {
  local want="$1"
  for _ in $(seq 1 30); do
    if [[ "$want" == "up" ]] && docker info >/dev/null 2>&1; then
      return 0
    fi
    if [[ "$want" == "down" ]] && ! docker info >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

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

# env get reports RUNNING before the sidecar session is back. Submit then
# fails with supervisor is not connected. env status is the same observation
# the other lab gates use.
supervisor_of() {
  cli env status "$1" --project "$2" 2>/dev/null | awk '$1=="supervisor" {print $2}'
}

wait_supervisor() {
  local name="$1"
  local project="$2"
  local want="$3"
  for _ in $(seq 1 60); do
    [[ "$(supervisor_of "$name" "$project")" == "$want" ]] && return 0
    sleep 0.5
  done
  return 1
}

job_status_of() {
  cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}'
}

job_is_active() {
  local status
  status="$(job_status_of "$1")"
  [[ "$status" == "STARTING" || "$status" == "RUNNING" || "$status" == "CANCELING" ]]
}

export_state() {
  sql "$db" "SELECT state FROM backup_exports WHERE name = '$1'"
}

barrier_closed() {
  sql "$db" "SELECT closed FROM maintenance_barrier WHERE id = 1"
}

restore_clean() {
  local root="$1"
  rm -rf "$root"
  install -d -m 0700 "$root/storage" "$root/ca"
  rm -f "$root/aic.db" "$root/aic.db-wal" "$root/aic.db-shm" "$root/aic.db.restoring"
}

# Project ids stay allocated on the XFS filesystem after a restore writes them.
# A later restore of the same export needs a fresh filesystem.
fresh_restore_fs() {
  if mountpoint -q "$restore_mnt"; then
    if ! umount "$restore_mnt"; then
      fail "restore XFS image stayed mounted"
      echo "m9 gates: ${fails} failed"
      exit 1
    fi
  fi
  if ! dd if=/dev/zero of="$restore_img" bs=1M count=1024 status=none; then
    fail "restore XFS image was not created"
    echo "m9 gates: ${fails} failed"
    exit 1
  fi
  if ! mkfs.xfs -f "$restore_img" >/dev/null; then
    fail "restore XFS image was not formatted"
    echo "m9 gates: ${fails} failed"
    exit 1
  fi
  install -d -m 0755 "$restore_mnt"
  if ! mount -o loop,prjquota "$restore_img" "$restore_mnt"; then
    fail "restore XFS image did not mount"
    echo "m9 gates: ${fails} failed"
    exit 1
  fi
  if ! mountpoint -q "$restore_mnt"; then
    fail "restore mount point is missing"
    echo "m9 gates: ${fails} failed"
    exit 1
  fi
}

do_restore() {
  local from="$1"
  local root="$2"
  local sock="$3"
  "$aicd" restore \
    --from "$from" --db "$root/aic.db" --migrations "$migrations" \
    --storage-root "$root/storage" --ca-dir "$root/ca" --socket "$sock" \
    "${remap[@]}"
}

if ! start_daemon; then
  fail "BR-01 aicd did not start"
  cat /tmp/aic-m9-daemon.log >&2 || true
  echo "m9 gates: ${fails} failed"
  exit 1
fi
pass "BR-01 aicd listened with an export root"

ws="$(cli workspace create m9 --idempotency-key m9-ws | awk '{print $1}')"
proj="$(cli project create app --workspace "$ws" --idempotency-key m9-proj | awk '{print $1}')"
env_row="$(cli env create web --project "$proj" --idempotency-key m9-env)"
env_id="$(echo "$env_row" | awk '{print $1}')"
cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m9-config >/dev/null
data="$(cli storage create --project "$proj" --kind DATA --bytes 2147483648 --inodes 10000 --idempotency-key m9-data | awk '{print $1}')"
payload="$storage/resources/$data/payload"
echo hello > "$payload/hello.txt"
net="$(cli network create --project "$proj" --name m9-net --profile INTERNAL --idempotency-key m9-net | awk '{print $1}')"
if [[ -z "$net" ]]; then
  fail "BR-01 network create failed"
  echo "m9 gates: ${fails} failed"
  exit 1
fi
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
  fail "BR-01 network did not become READY"
  echo "m9 gates: ${fails} failed"
  exit 1
fi
if ! cli network bind --project "$proj" --env "$env_id" --network "$net" --role PRIVATE >/dev/null; then
  fail "BR-01 network bind failed"
  echo "m9 gates: ${fails} failed"
  exit 1
fi

other_net="$(cli network create --project "$proj" --name m9-other --profile INTERNAL --idempotency-key m9-other | awk '{print $1}')"
for _ in $(seq 1 30); do
  [[ "$(cli network inspect "$other_net" | awk '{print $3}')" == "READY" ]] && break
  sleep 1
done
if [[ "$(cli network inspect "$other_net" | awk '{print $3}')" != "READY" ]]; then
  fail "BR-08 the second network did not become READY"
fi

# BR-01 quiet refusals
if cli env start web --project "$proj" --idempotency-key m9-start >/tmp/aic-m9-start.txt 2>&1 && wait_env "$env_id" RUNNING; then
  if ! serving; then
    fail "BR-01 daemon was not serving while an environment was running"
  elif cli backup create running >/tmp/aic-m9-br01-run.txt 2>&1; then
    fail "BR-01 export succeeded while an environment was running"
  else
    pass "BR-01 export refused a running environment"
  fi
  # A submitted job stays PENDING until the supervisor is connected and the
  # attachment is AUTHORIZED. BR-01 refuses STARTING, RUNNING, and CANCELING.
  # PENDING is not that evidence. Launch can wait on the lab reconcile period.
  job=""
  job_status=""
  : >/tmp/aic-m9-job-run.txt
  wait_supervisor web "$proj" connected || true
  for _ in $(seq 1 45); do
    [[ "$(sql "$db" "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id'")" == "AUTHORIZED" ]] && break
    sleep 1
  done
  for _ in $(seq 1 40); do
    if cli job run --project "$proj" --env web --idempotency-key m9-job --log-max-bytes 65536 -- sleep 30 >/tmp/aic-m9-job-run.txt 2>&1; then
      job="$(awk 'NR==1 {print $1}' /tmp/aic-m9-job-run.txt)"
      [[ -n "$job" ]] && break
    fi
    sleep 0.5
  done
  if [[ -n "$job" ]]; then
    for _ in $(seq 1 90); do
      job_status="$(job_status_of "$job")"
      job_is_active "$job" && break
      sleep 1
    done
  fi
  if [[ -z "$job" ]] || ! job_is_active "$job"; then
    fail "BR-01 job was not active"
    note "BR-01 job ${job:-missing} status ${job_status:-missing} supervisor $(supervisor_of web "$proj") env $(cli env get "$env_id" 2>/dev/null | awk '{print $4}') attachment $(sql "$db" "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id'")"
    cat /tmp/aic-m9-job-run.txt >&2 || true
    if [[ -n "$job" ]]; then
      cli job get "$job" >&2 || true
    fi
    tail -n 40 /tmp/aic-m9-daemon.log >&2 || true
  elif ! serving; then
    fail "BR-01 daemon was not serving while a job was active"
  elif ! job_is_active "$job"; then
    fail "BR-01 job was not active"
    note "BR-01 job $job left ${job_status:-missing} before the export refusal"
    cli job get "$job" >&2 || true
  elif cli backup create active-job >/tmp/aic-m9-br01-job.txt 2>&1; then
    fail "BR-01 export succeeded while a job was active"
    note "BR-01 job $job status $(job_status_of "$job") during the export"
    cat /tmp/aic-m9-br01-job.txt >&2 || true
  else
    pass "BR-01 export refused an active job"
  fi
  cli job cancel "$job" >/dev/null 2>&1 || true
  cli env stop web --project "$proj" --idempotency-key m9-stop >/dev/null
  if ! wait_env "$env_id" STOPPED; then
    fail "BR-01 environment did not stop"
  fi
else
  fail "BR-01 environment did not start"
fi

stop_daemon
env_obs="$(sql "$db" "SELECT observed_state FROM environments WHERE id = '$env_id'")"
if [[ "$env_obs" != "STOPPED" && "$env_obs" != "ABSENT" ]]; then
  fail "BR-01 environment was ${env_obs:-missing} before the later quiet checks"
fi
python3 - "$db" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("INSERT INTO operations (id, scope_type, scope_id, idempotency_key, fingerprint, payload, state, operation_type, target_id, revision, created_at) VALUES ('op-exec','PROJECT','p','exec-key',x'00',x'00','EXECUTING','TEST','t',1,'t')")
con.commit()
PY
if start_daemon; then
  if [[ "$env_obs" != "STOPPED" && "$env_obs" != "ABSENT" ]]; then
    fail "BR-01 unfinished-operation refusal was not isolated"
  elif ! serving; then
    fail "BR-01 daemon was not serving with an unfinished operation"
  elif cli backup create unfinished >/tmp/aic-m9-br01-op.txt 2>&1; then
    fail "BR-01 export succeeded with an unfinished operation"
  else
    pass "BR-01 export refused an unfinished operation"
  fi
else
  fail "BR-01 daemon did not restart after the unfinished operation fixture"
fi
stop_daemon
python3 - "$db" "$proj" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("UPDATE operations SET state = 'FAILED' WHERE id = 'op-exec'")
con.execute("INSERT INTO storage_resources (id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid, created_at) VALUES ('res-prov', ?, 'DATA', 'PROVISIONING', 1, 'res-prov', 0, 0, 't')", (sys.argv[2],))
con.commit()
PY
if start_daemon; then
  if [[ "$env_obs" != "STOPPED" && "$env_obs" != "ABSENT" ]]; then
    fail "BR-01 in-progress-resource refusal was not isolated"
  elif ! serving; then
    fail "BR-01 daemon was not serving with an in-progress resource"
  elif cli backup create in-progress >/tmp/aic-m9-br01-res.txt 2>&1; then
    fail "BR-01 export succeeded with an in-progress resource"
  else
    pass "BR-01 export refused an in-progress resource"
  fi
else
  fail "BR-01 daemon did not restart after the in-progress resource fixture"
fi
stop_daemon
python3 - "$db" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("UPDATE storage_resources SET state = 'PROVISION_FAILED' WHERE id = 'res-prov'")
con.commit()
PY

# aicd needs Docker to start. Stop Docker only after the daemon is serving,
# then require a refused export. A daemon that never starts is not a refusal.
if ! start_daemon; then
  fail "BR-01 daemon did not restart before the unavailable Docker check"
else
  systemctl stop docker.service docker.socket
  if [[ "$env_obs" != "STOPPED" && "$env_obs" != "ABSENT" ]]; then
    fail "BR-01 unavailable-Docker refusal was not isolated"
  elif ! wait_docker down; then
    fail "BR-01 Docker remained available"
  elif ! serving; then
    fail "BR-01 daemon was not serving while Docker was unavailable"
    cat /tmp/aic-m9-daemon.log >&2 || true
  elif cli backup create nodocker >/tmp/aic-m9-br01-docker.txt 2>&1; then
    fail "BR-01 export succeeded with Docker unavailable"
  elif docker info >/dev/null 2>&1; then
    fail "BR-01 Docker returned before the unavailable-daemon refusal"
  else
    pass "BR-01 export refused an unavailable Docker daemon"
  fi
  stop_daemon
fi
systemctl reset-failed docker.service docker.socket >/dev/null 2>&1 || true
systemctl start docker.socket docker.service
if ! wait_docker up; then
  fail "BR-01 Docker did not return"
  echo "m9 gates: ${fails} failed"
  exit 1
fi
if ! start_daemon; then
  fail "BR-01 daemon did not start after Docker returned"
  echo "m9 gates: ${fails} failed"
  exit 1
fi

# BR-01 container started by hand during the copy
# A 32 MiB file copies faster than docker run, so the after-copy snapshot
# can miss the container. One gibibyte keeps the copy open long enough.
dd if=/dev/zero of="$payload/big.bin" bs=1M count=1024 status=none
cli backup create during-copy >/tmp/aic-m9-br01-copy.txt 2>&1 &
copy_pid="$!"
capturing=0
for _ in $(seq 1 100); do
  if [[ -d "$export_root/during-copy/resources" && "$(export_state during-copy)" == "CAPTURING" ]]; then
    capturing=1
    break
  fi
  sleep 0.1
done
if [[ "$capturing" != "1" ]]; then
  fail "BR-01 copy did not stay in CAPTURING long enough to start a container"
fi
docker run -d --label aic.environment_id=hand --name aic-m9-hand "$image" sleep 30 >/dev/null
running=0
for _ in $(seq 1 50); do
  if [[ "$(docker inspect -f '{{.State.Running}}' aic-m9-hand 2>/dev/null || true)" == "true" ]]; then
    running=1
    break
  fi
  sleep 0.1
done
if [[ "$running" != "1" ]]; then
  fail "BR-01 hand-started container did not run"
fi
held_capturing=0
if [[ "$(export_state during-copy)" == "CAPTURING" ]]; then
  held_capturing=1
else
  fail "BR-01 export left CAPTURING before the hand-started container ran"
fi
wait "$copy_pid" || true
docker rm -f aic-m9-hand >/dev/null 2>&1 || true
state="$(export_state during-copy)"
if [[ "$capturing" == "1" && "$running" == "1" && "$held_capturing" == "1" && "$state" == "FAILED" ]]; then
  pass "BR-01 a container started during the copy failed the export"
else
  fail "BR-01 copy-time container left export state ${state:-missing}"
fi
rm -f "$payload/big.bin" "$export_root/during-copy/manifest.json"
rm -rf "$export_root/during-copy"

# BR-04 fidelity, including FIFO refusal
python3 - "$payload" <<'PY'
import os, socket, sys
root = sys.argv[1]
os.makedirs(os.path.join(root, "empty"), exist_ok=True)
os.symlink("hello.txt", os.path.join(root, "link"))
os.link(os.path.join(root, "hello.txt"), os.path.join(root, "hard"))
open(os.path.join(root, "odd-\udcff"), "w").write("x")
sock = socket.socket(socket.AF_UNIX)
sock.bind(os.path.join(root, "sock"))
sock.close()
os.system("setfattr -n user.m9 -v kept " + os.path.join(root, "hello.txt"))
os.makedirs(os.path.join(root, "repo"), exist_ok=True)
PY
git -C "$payload/repo" init >/dev/null
git -C "$payload/repo" config user.email m9@example.test
git -C "$payload/repo" config user.name m9
echo one > "$payload/repo/tracked.txt"
git -C "$payload/repo" add tracked.txt
git -C "$payload/repo" commit -m one >/dev/null
echo two > "$payload/repo/tracked.txt"
echo local > "$payload/repo/untracked.txt"
mkfifo "$payload/pipe"
if [[ ! -p "$payload/pipe" ]]; then
  fail "BR-04 FIFO fixture was not created"
elif ! serving; then
  fail "BR-04 daemon was not serving for the FIFO refusal"
elif cli backup create fifo >/tmp/aic-m9-br04-fifo.txt 2>&1; then
  fail "BR-04 export accepted a FIFO"
else
  pass "BR-04 a FIFO refused the export"
fi
rm -f "$payload/pipe"
export_from="$(date +%s.%N)"
if cli backup create fidelity >/tmp/aic-m9-br04.txt 2>&1; then
  echo "m9 export_seconds $(elapsed "$export_from")"
  pass "BR-04 fidelity export became AVAILABLE"
else
  fail "BR-04 fidelity export failed"
  cat /tmp/aic-m9-br04.txt >&2 || true
fi

# BR-02 barrier
dd if=/dev/zero of="$payload/big.bin" bs=1M count=8 status=none
stop_daemon
if start_daemon mid_backup_payload; then
  cli backup create barrier >/tmp/aic-m9-br02.txt 2>&1 &
  for _ in $(seq 1 50); do
    [[ "$(barrier_closed)" == "1" ]] && break
    sleep 0.1
  done
  if [[ "$(barrier_closed)" != "1" ]]; then
    fail "BR-02 barrier did not close"
  else
    if cli workspace create blocked --idempotency-key m9-blocked >/tmp/aic-m9-br02-ws.txt 2>&1; then
      fail "BR-02 a workspace create succeeded while the barrier was closed"
    else
      pass "BR-02 a state-changing request was refused while the barrier was closed"
    fi
    if cli env start web --project "$proj" --idempotency-key m9-race >/tmp/aic-m9-br02-start.txt 2>&1; then
      fail "BR-02 a start succeeded while the barrier was closed"
    else
      pass "BR-02 a start racing the barrier was refused"
    fi
    if [[ "$(barrier_closed)" != "1" ]]; then
      fail "BR-02 barrier opened before the read check"
    elif cli workspace list >/tmp/aic-m9-br02-list.txt 2>&1; then
      pass "BR-02 reads worked while the barrier was closed"
    else
      fail "BR-02 a read failed while the barrier was closed"
    fi
  fi
  kill_daemon
else
  fail "BR-02 failpoint daemon did not start"
fi
rm -f "$payload/big.bin"
rm -rf "$export_root/barrier"
if ! start_daemon; then
  fail "BR-02 daemon did not recover"
fi
if [[ "$(barrier_closed)" == "0" ]]; then
  pass "BR-02 restart lifted the barrier"
else
  fail "BR-02 barrier stayed closed after restart"
fi

# BR-03 interruption
crash_export() {
  local point="$1"
  local name="$2"
  stop_daemon
  rm -rf "$export_root/$name"
  if ! start_daemon "$point"; then
    fail "BR-03 daemon did not start for $point"
    return
  fi
  cli backup create "$name" >/tmp/aic-m9-br03-"$name".txt 2>&1 &
  create_pid="$!"
  sleep 1
  kill_daemon
  wait "$create_pid" 2>/dev/null || true
  if ! start_daemon; then
    fail "BR-03 daemon did not restart after $point"
    return
  fi
  local state closed
  state="$(export_state "$name")"
  closed="$(barrier_closed)"
  if [[ "$closed" != "0" ]]; then
    fail "BR-03 $point left the barrier closed"
    return
  fi
  if [[ "$point" == "after_manifest_rename" ]]; then
    if [[ "$state" == "AVAILABLE" || "$state" == "FAILED" ]]; then
      pass "BR-03 $point left a terminal export and an open platform"
    else
      fail "BR-03 $point left export state ${state:-missing}"
    fi
  elif [[ "$state" == "FAILED" ]]; then
    pass "BR-03 $point left FAILED and an open platform"
  else
    fail "BR-03 $point left export state ${state:-missing}"
  fi
}
crash_export after_barrier_commit crash-barrier
crash_export after_backup_db_copy crash-db
crash_export mid_backup_payload crash-payload
crash_export after_manifest_rename crash-manifest
if cli backup create after-crash >/tmp/aic-m9-br03-fresh.txt 2>&1; then
  pass "BR-03 a fresh export succeeded after the crashes"
else
  fail "BR-03 a fresh export failed after the crashes"
fi

install -d -m 0700 /tmp/aic-m9-full
dd if=/dev/zero of=/tmp/aic-m9-full.img bs=1M count=8 status=none
mkfs.ext4 -F /tmp/aic-m9-full.img >/dev/null
if ! mount -o loop /tmp/aic-m9-full.img /tmp/aic-m9-full; then
  fail "BR-03 small export filesystem did not mount"
else
  chmod 0700 /tmp/aic-m9-full
  stop_daemon
  export_root=/tmp/aic-m9-full
  if start_daemon; then
    dd if=/dev/zero of=/tmp/aic-m9-full/fill bs=1M count=7 status=none || true
    if cli backup create full >/tmp/aic-m9-br03-full.txt 2>&1; then
      fail "BR-03 export succeeded on a full destination"
    else
      state="$(export_state full)"
      if [[ "$(barrier_closed)" == "0" && "$state" == "FAILED" ]]; then
        pass "BR-03 a full destination left the platform open and no AVAILABLE export"
      else
        fail "BR-03 full destination state ${state:-missing} barrier $(barrier_closed)"
      fi
    fi
  else
    fail "BR-03 daemon did not start on the small export filesystem"
  fi
fi
stop_daemon
umount /tmp/aic-m9-full >/dev/null 2>&1 || true
rm -f /tmp/aic-m9-full.img
export_root=/var/tmp/aic-m9-exports
if ! start_daemon; then
  fail "BR-03 daemon did not return to the export root"
fi

# BR-08 fixtures for the waiting export: a published port and an owner inside
# the subordinate range.
exp_id=""
saved_port=""
cli network service --project "$proj" --env "$env_id" --network "$net" --port 3000 --protocol tcp --path / --alias web --success-status 200 >/tmp/aic-m9-svc.txt 2>&1 || true
if ! start_gateway; then
  fail "BR-08 the gateway did not connect to the source daemon"
  cat /tmp/aic-m9-gateway.log >&2 || true
else
  exp_id="$(cli expose web 3000 --project "$proj" --idempotency-key m9-expose 2>/tmp/aic-m9-expose.err | awk '{print $1}')"
  saved_port="$(sql "$db" "SELECT host_port FROM listener_reservations WHERE exposure_id = '$exp_id' AND published = 1 AND state = 'BOUND'")"
  if [[ -z "$exp_id" || -z "$saved_port" ]]; then
    fail "BR-08 the source exposure did not publish a port"
    cat /tmp/aic-m9-svc.txt /tmp/aic-m9-expose.err >&2 || true
  fi
fi
stop_gateway
data_gen="$(cli storage get "$data" | awk '{print $4}')"
if ! cli storage chown "$data" --project "$proj" --generation "$data_gen" --idempotency-key m9-chown >/tmp/aic-m9-chown.txt 2>&1; then
  fail "BR-08 the source payload chown failed"
  cat /tmp/aic-m9-chown.txt >&2 || true
fi
source_uid="$(stat -c %u "$payload")"

# BR-09 waiting job, taken before the payload is damaged
cli job run --project "$proj" --env web --idempotency-key m9-pending --log-max-bytes 65536 -- /bin/true >/tmp/aic-m9-pending.txt 2>&1 || true
pending_job="$(awk '{print $1}' /tmp/aic-m9-pending.txt)"
pending_status="$(cli job get "$pending_job" | awk '{print $2}')"
if [[ "$pending_status" != "PENDING" ]]; then
  fail "BR-09 job status before export is ${pending_status:-missing}"
elif cli backup create waiting >/tmp/aic-m9-br09-export.txt 2>&1; then
  pass "BR-09 export accepted a PENDING job"
else
  fail "BR-09 export with a PENDING job failed"
fi

# BR-05 damaged resource
stop_daemon
rm -rf "$storage/resources/$data"
python3 - "$db" "$data" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.execute("UPDATE storage_resources SET state = 'RECOVERY_REQUIRED' WHERE id = ?", (sys.argv[2],))
con.commit()
PY
if start_daemon; then
  damaged="$(cli storage get "$data" | awk '{print $3}')"
  if [[ "$damaged" != "RECOVERY_REQUIRED" ]]; then
    fail "BR-05 resource state is ${damaged:-missing}"
  elif cli backup create damaged >/tmp/aic-m9-br05.txt 2>&1; then
    fail "BR-05 export accepted a damaged resource by default"
  else
    pass "BR-05 export refused a damaged resource by default"
  fi
  if [[ "$damaged" != "RECOVERY_REQUIRED" ]]; then
    fail "BR-05 accept-missing was not tried on a damaged resource"
  elif cli backup create damaged-ok --accept-missing "$data" >/tmp/aic-m9-br05-ok.txt 2>&1; then
    pass "BR-05 export accepted the damaged resource by id"
  else
    fail "BR-05 accept-missing export failed"
  fi
else
  fail "BR-05 daemon did not start after the payload was removed"
fi

stop_daemon
docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true

# Restore XFS target
fresh_restore_fs

# BR-06 rejected input
if [[ ! -f "$export_root/fidelity/manifest.json" ]]; then
  fail "BR-06 fidelity export is missing"
fi
copy_export() {
  rm -rf /tmp/aic-m9-bad
  if [[ ! -f "$export_root/fidelity/manifest.json" ]]; then
    fail "BR-06 fidelity export is missing"
    return 1
  fi
  if ! cp -a "$export_root/fidelity" /tmp/aic-m9-bad; then
    fail "BR-06 fidelity export could not be copied"
    return 1
  fi
}
reject_restore() {
  local label="$1"
  restore_clean "$restore_mnt/target"
  if [[ ! -e /tmp/aic-m9-bad ]]; then
    fail "BR-06 $label was not prepared"
  elif do_restore /tmp/aic-m9-bad "$restore_mnt/target" /tmp/aic-m9-restore.sock >/tmp/aic-m9-br06.txt 2>&1; then
    fail "BR-06 restore accepted $label"
  elif [[ -e "$restore_mnt/target/aic.db" ]]; then
    fail "BR-06 $label published a database"
  elif grep -q "already used" /tmp/aic-m9-br06.txt; then
    fail "BR-06 $label failed because a project id was already used"
    cat /tmp/aic-m9-br06.txt >&2 || true
  else
    pass "BR-06 restore rejected $label"
  fi
}
copy_export
printf 'x' >> /tmp/aic-m9-bad/manifest.json
reject_restore "a changed manifest"
copy_export
list="$(find /tmp/aic-m9-bad/files -type f | head -n 1)"
if [[ -z "$list" ]]; then
  fail "BR-06 file list fixture is missing"
else
  printf 'x' >> "$list"
  reject_restore "a changed file list"
fi
copy_export
pay="$(find /tmp/aic-m9-bad/resources -type f | head -n 1)"
if [[ -z "$pay" ]]; then
  fail "BR-06 payload fixture is missing"
else
  printf 'x' >> "$pay"
  reject_restore "a changed payload"
fi
copy_export
printf 'x' >> /tmp/aic-m9-bad/aic.db
reject_restore "a changed database"
copy_export
rm -f /tmp/aic-m9-bad/aic.db
reject_restore "a missing file"
copy_export
mkdir -p /tmp/aic-m9-bad/resources/extra/payload
reject_restore "an extra resource"
copy_export
python3 - <<'PY'
import json
p="/tmp/aic-m9-bad/manifest.json"
with open(p) as f:
    man=json.load(f)
man["format_version"]=99
with open(p,"w") as f:
    json.dump(man,f)
PY
reject_restore "an unknown version"
restore_clean "$restore_mnt/target"
touch "$restore_mnt/target/aic.db"
if [[ ! -f "$export_root/fidelity/manifest.json" ]]; then
  fail "BR-06 dirty-target check had no fidelity export"
elif do_restore "$export_root/fidelity" "$restore_mnt/target" /tmp/aic-m9-restore.sock >/tmp/aic-m9-br06-dirty.txt 2>&1; then
  fail "BR-06 restore accepted a dirty target"
else
  pass "BR-06 restore rejected a target that is not clean"
fi

# BR-10 restore crash
fresh_restore_fs
restore_clean "$restore_mnt/crash-payload"
if AIC_FAILPOINT=mid_restore_payload do_restore "$export_root/fidelity" "$restore_mnt/crash-payload" /tmp/aic-m9-restore.sock >/tmp/aic-m9-br10-payload.txt 2>&1; then
  fail "BR-10 restore finished despite mid_restore_payload"
elif [[ -e "$restore_mnt/crash-payload/aic.db" ]]; then
  fail "BR-10 payload crash published a database"
elif ! grep -q failpoint /tmp/aic-m9-br10-payload.txt; then
  fail "BR-10 payload crash did not stop at mid_restore_payload"
  cat /tmp/aic-m9-br10-payload.txt >&2 || true
else
  pass "BR-10 a payload crash published no database"
fi
fresh_restore_fs
restore_clean "$restore_mnt/crash-db"
if AIC_FAILPOINT=before_restore_db_publish do_restore "$export_root/fidelity" "$restore_mnt/crash-db" /tmp/aic-m9-restore.sock >/tmp/aic-m9-br10-db.txt 2>&1; then
  fail "BR-10 restore finished despite before_restore_db_publish"
elif [[ -e "$restore_mnt/crash-db/aic.db" ]]; then
  fail "BR-10 database crash published the database"
elif ! grep -q failpoint /tmp/aic-m9-br10-db.txt; then
  fail "BR-10 database crash did not stop at before_restore_db_publish"
  cat /tmp/aic-m9-br10-db.txt >&2 || true
else
  pass "BR-10 a crash before the database rename published no database"
fi

# Successful restore of the waiting-job export
fresh_restore_fs
restore_clean "$restore_mnt/live"
if do_restore "$export_root/waiting" "$restore_mnt/live" /tmp/aic-m9-live.sock >/tmp/aic-m9-restore-live.txt 2>&1; then
  pass "BR-09 restore published the waiting-job export"
else
  fail "BR-09 restore of the waiting-job export failed"
  cat /tmp/aic-m9-restore-live.txt >&2 || true
fi

# BR-10 first start crash
db="$restore_mnt/live/aic.db"
storage="$restore_mnt/live/storage"
ca="$restore_mnt/live/ca"
socket=/tmp/aic-m9-live.sock
gw_sock=/tmp/aic-m9-live-gw.sock
if start_daemon after_restore_authority; then
  fail "BR-10 first start continued after after_restore_authority"
  stop_daemon
else
  pending="$(sql "$db" "SELECT pending FROM restore_state WHERE id = 1")"
  if ! grep -q failpoint /tmp/aic-m9-daemon.log; then
    fail "BR-10 first start crash did not stop at after_restore_authority"
    cat /tmp/aic-m9-daemon.log >&2 || true
  elif [[ "$pending" == "1" ]]; then
    pass "BR-10 first start crash left restore pending"
  else
    fail "BR-10 first start crash cleared the restore mark"
  fi
fi
if start_daemon; then
  job_status="$(sql "$db" "SELECT status FROM jobs WHERE id = '$pending_job'")"
  env_obs="$(sql "$db" "SELECT observed_state FROM environments WHERE id = '$env_id'")"
  env_des="$(sql "$db" "SELECT desired_state FROM environments WHERE id = '$env_id'")"
  if [[ "$job_status" == "CANCELED" && "$env_des" == "STOPPED" && "$env_obs" != "RUNNING" ]]; then
    pass "BR-09 restored PENDING job was canceled and the environment did not start"
  else
    fail "BR-09 job ${job_status:-missing} env ${env_des:-?}/${env_obs:-?}"
  fi
  if cli workspace create after --idempotency-key m9-after >/tmp/aic-m9-after.txt 2>&1; then
    pass "BR-10 admission opened after the restore mark cleared"
  else
    fail "BR-10 admission stayed closed after first start"
  fi
else
  fail "BR-10 restored daemon did not start"
  cat /tmp/aic-m9-daemon.log >&2 || true
fi

# Occupied port: check the restored listener path on the live restore before
# the XFS image is remade for the next restore.
stop_daemon
python3 - "${saved_port:-20000}" <<'PY' &
import socket, sys, time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1])))
s.listen(1)
time.sleep(120)
PY
hold_pid="$!"
db="$restore_mnt/live/aic.db"
storage="$restore_mnt/live/storage"
ca="$restore_mnt/live/ca"
socket=/tmp/aic-m9-live.sock
gw_sock=/tmp/aic-m9-live-gw.sock
if ! start_daemon; then
  fail "BR-08 the restored daemon did not start with the saved port occupied"
elif ! start_gateway; then
  fail "BR-08 the gateway did not connect to the restored daemon"
  cat /tmp/aic-m9-gateway.log >&2 || true
else
  obs=""
  for _ in $(seq 1 40); do
    obs="$(sql "$db" "SELECT observed_state FROM service_exposures WHERE id = '$exp_id'")"
    [[ "$obs" == "PORT_CONFLICT" ]] && break
    sleep 1
  done
  ports="$(sql "$db" "SELECT host_port FROM listener_reservations WHERE exposure_id = '$exp_id' AND state != 'RELEASED'")"
  if [[ -n "$saved_port" && "$obs" == "PORT_CONFLICT" && "$ports" == "$saved_port" ]]; then
    pass "BR-08 an occupied saved port became PORT_CONFLICT and kept its port"
  else
    fail "BR-08 occupied port left exposure ${obs:-missing} on port ${ports:-missing}, saved ${saved_port:-missing}"
  fi
  if cli workspace create occupied --idempotency-key m9-occupied >/tmp/aic-m9-occupied.txt 2>&1; then
    pass "BR-08 unrelated objects stayed usable with the port occupied"
  else
    fail "BR-08 a workspace create failed with the port occupied"
  fi
fi
stop_daemon
kill "$hold_pid" >/dev/null 2>&1 || true

# BR-05 resource stays RECOVERY_REQUIRED after restore of the accepted omission
if [[ -f "$export_root/damaged-ok/manifest.json" ]]; then
  stop_daemon
  fresh_restore_fs
  restore_clean "$restore_mnt/damaged"
  if do_restore "$export_root/damaged-ok" "$restore_mnt/damaged" /tmp/aic-m9-damaged.sock >/tmp/aic-m9-br05-restore.txt 2>&1; then
    state="$(sql "$restore_mnt/damaged/aic.db" "SELECT state FROM storage_resources WHERE id = '$data'")"
    if [[ "$state" == "RECOVERY_REQUIRED" && ! -d "$restore_mnt/damaged/storage/resources/$data/payload" ]]; then
      pass "BR-05 restored damaged resource stayed RECOVERY_REQUIRED"
    else
      fail "BR-05 restored damaged resource state ${state:-missing}"
    fi
  else
    fail "BR-05 restore of the accepted omission failed"
    cat /tmp/aic-m9-br05-restore.txt >&2 || true
  fi
else
  fail "BR-05 accepted omission export is missing"
fi

# BR-04 restore fidelity from the fidelity export
stop_daemon
fresh_restore_fs
restore_clean "$restore_mnt/fidelity"
restore_from="$(date +%s.%N)"
if do_restore "$export_root/fidelity" "$restore_mnt/fidelity" /tmp/aic-m9-fid.sock >/tmp/aic-m9-br04-restore.txt 2>&1; then
  echo "m9 restore_seconds $(elapsed "$restore_from")"
  got="$restore_mnt/fidelity/storage/resources/$data/payload"
  if python3 - "$got" <<'PY'
import os, sys
root = sys.argv[1]
with open(os.path.join(root, "odd-\udcff")) as f:
    ok = f.read() == "x"
ok = ok and os.path.samefile(os.path.join(root, "hello.txt"), os.path.join(root, "hard"))
ok = ok and os.readlink(os.path.join(root, "link")) == "hello.txt"
sys.exit(0 if ok else 1)
PY
  then
    pass "BR-04 restore kept the non-UTF-8 name, the hard link, and the symlink target"
  else
    fail "BR-04 restore lost the non-UTF-8 name, the hard link, or the symlink target"
  fi
  if [[ -L "$got/link" && -f "$got/hard" && -d "$got/empty" && -S "$got/sock" ]] && getfattr -n user.m9 "$got/hello.txt" 2>/dev/null | grep -q kept; then
    if git -C "$got/repo" status --porcelain | grep -q untracked && git -C "$got/repo" log --oneline | grep -q one; then
      pass "BR-04 restore kept Git state, links, socket, empty directory, and xattr"
    else
      fail "BR-04 restore lost Git state"
    fi
  else
    fail "BR-04 restore lost a fidelity entry"
  fi
else
  fail "BR-04 restore of the fidelity export failed"
  cat /tmp/aic-m9-br04-restore.txt >&2 || true
fi

# BR-08 changed host
stop_daemon
saved_subuid=""
if grep -q '^dockremap:' /etc/subuid; then
  saved_subuid="$(grep '^dockremap:' /etc/subuid)"
  saved_subgid="$(grep '^dockremap:' /etc/subgid)"
  sed -i 's/^dockremap:[0-9]*:/dockremap:300000:/' /etc/subuid
  sed -i 's/^dockremap:[0-9]*:/dockremap:300000:/' /etc/subgid
  systemctl reset-failed docker.service docker.socket >/dev/null 2>&1 || true
  systemctl restart docker
  if ! wait_docker up; then
    fail "BR-08 Docker did not return after the subordinate range change"
  fi
fi
fresh_restore_fs
restore_clean "$restore_mnt/changed"
if do_restore "$export_root/waiting" "$restore_mnt/changed" /tmp/aic-m9-changed.sock >/tmp/aic-m9-br08-restore.txt 2>&1; then
  db="$restore_mnt/changed/aic.db"
  storage="$restore_mnt/changed/storage"
  ca="$restore_mnt/changed/ca"
  socket=/tmp/aic-m9-changed.sock
  gw_sock=/tmp/aic-m9-changed-gw.sock
  if [[ -n "$saved_subuid" ]]; then
    old_base="$(echo "$saved_subuid" | cut -d: -f2)"
    want_uid=$((source_uid - old_base + 300000))
    got_uid="$(stat -c %u "$storage/resources/$data/payload")"
    file_uid="$(stat -c %u "$storage/resources/$data/payload/hello.txt")"
    if [[ "$source_uid" -ge "$old_base" && "$got_uid" == "$want_uid" && "$file_uid" == "$want_uid" ]]; then
      pass "BR-08 owners moved into the changed subordinate range"
    else
      fail "BR-08 source owner $source_uid restored as $got_uid and $file_uid, want $want_uid"
    fi
  else
    fail "BR-08 the guest has no dockremap range to change"
  fi
  if start_daemon "" "10.211.0.0/16"; then
    net_state="$(sql "$db" "SELECT state FROM network_resources WHERE id = '$net'")"
    if [[ "$net_state" == "RECOVERY_REQUIRED" ]]; then
      pass "BR-08 a subnet outside the new pool stayed RECOVERY_REQUIRED"
    else
      saved_subnet="$(sql "$db" "SELECT subnet FROM network_instances WHERE network_id = '$net' ORDER BY generation DESC LIMIT 1")"
      fail "BR-08 network state ${net_state:-missing} on the smaller pool subnet ${saved_subnet:-missing}"
      cat /tmp/aic-m9-daemon.log >&2 || true
    fi
    if cli workspace create changed --idempotency-key m9-changed >/tmp/aic-m9-br08-ws.txt 2>&1; then
      pass "BR-08 unrelated objects stayed usable"
    else
      fail "BR-08 a workspace create failed on the changed host"
    fi
    stop_daemon
  else
    fail "BR-08 restored daemon did not start on the smaller pool"
    cat /tmp/aic-m9-daemon.log >&2 || true
  fi
else
  fail "BR-08 restore onto the changed host failed"
  cat /tmp/aic-m9-br08-restore.txt >&2 || true
fi

if [[ -n "$saved_subuid" ]]; then
  sed -i "s/^dockremap:.*/${saved_subuid}/" /etc/subuid
  sed -i "s/^dockremap:.*/${saved_subgid}/" /etc/subgid
  systemctl reset-failed docker.service docker.socket >/dev/null 2>&1 || true
  systemctl restart docker
  if ! wait_docker up; then
    fail "BR-08 Docker did not return after the subordinate range restore"
  fi
fi

# BR-08 overlapping subnet. A host route takes the first saved subnet. The
# second network is the control: it must be provisioned again.
# Docker used another data root while the range was changed, so bridges it no
# longer knows are deleted by link name.
stop_daemon
docker network ls --format '{{.Name}}' | grep -E '^(aicbr|m9-net|m9-other)' | xargs -r docker network rm >/dev/null 2>&1 || true
ip -o link show type bridge | awk -F': ' '{print $2}' | grep '^aicbr' | xargs -r -n1 ip link delete
fresh_restore_fs
restore_clean "$restore_mnt/overlap"
if do_restore "$export_root/waiting" "$restore_mnt/overlap" /tmp/aic-m9-overlap.sock >/tmp/aic-m9-br08-overlap.txt 2>&1; then
  db="$restore_mnt/overlap/aic.db"
  storage="$restore_mnt/overlap/storage"
  ca="$restore_mnt/overlap/ca"
  socket=/tmp/aic-m9-overlap.sock
  gw_sock=/tmp/aic-m9-overlap-gw.sock
  saved_subnet="$(sql "$db" "SELECT subnet FROM network_instances WHERE network_id = '$net' ORDER BY generation DESC LIMIT 1")"
  ip link add aicm9ovl type dummy
  ip link set aicm9ovl up
  if ! ip route add "$saved_subnet" dev aicm9ovl; then
    fail "BR-08 the overlapping host route was not added for ${saved_subnet:-missing}"
  fi
  if start_daemon; then
    net_state="$(sql "$db" "SELECT state FROM network_resources WHERE id = '$net'")"
    other_state="$(sql "$db" "SELECT state FROM network_resources WHERE id = '$other_net'")"
    if [[ "$net_state" == "RECOVERY_REQUIRED" && "$other_state" == "READY" ]]; then
      pass "BR-08 an overlapping subnet stayed RECOVERY_REQUIRED and the other network became READY"
    else
      fail "BR-08 overlapping network ${net_state:-missing}, other network ${other_state:-missing}"
      cat /tmp/aic-m9-daemon.log >&2 || true
    fi
    stop_daemon
  else
    fail "BR-08 restored daemon did not start with an overlapping host route"
    cat /tmp/aic-m9-daemon.log >&2 || true
  fi
  ip link delete aicm9ovl
else
  fail "BR-08 restore for the overlapping subnet failed"
  cat /tmp/aic-m9-br08-overlap.txt >&2 || true
fi

echo "m9 data_bytes $(du -sb "$export_root/fidelity" 2>/dev/null | awk '{print $1}')"
echo "m9 file_count $(find "$export_root/fidelity" -type f | wc -l)"
echo "m9 gates: ${fails} failed"
exit "$fails"
