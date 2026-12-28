#!/usr/bin/env bash
# VG-08 CPU measurement and VG-10 combined pressure. Lab VM only.
# Pool sizes, cpu.weight, and PSI thresholds come from the lab fixture.
# Project admission weight is a VG-13 DRF input. It is not a kernel cpu.weight.
set -u
set -o pipefail

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
burn_pids=()
sock_file=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
note() { echo "NOTE $*"; }
until_true() {
  local n=$(($1 * 2))
  shift
  while ((n-- > 0)); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}
is_uint() { [[ "${1:-}" =~ ^[0-9]+$ ]]; }
job_is() { [[ "$(cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}')" == "$2" ]]; }
job_terminal() {
  local state
  state="$(cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}')"
  [[ "$state" == CANCELED || "$state" == FAILED || "$state" == SUCCEEDED || "$state" == TIMED_OUT || "$state" == LOST ]]
}
first_field() { awk 'NR==1 {print $1}'; }

read_uint_file() {
  local path="$1" val
  [[ -r "$path" ]] || return 1
  val="$(tr -d '[:space:]' <"$path")" || return 1
  is_uint "$val" || return 1
  printf '%s\n' "$val"
}
cpu_stat() {
  local file="$1/cpu.stat" key="$2" val
  [[ -r "$file" ]] || return 1
  val="$(awk -v k="$key" '$1 == k { print $2; found = 1 } END { if (!found) exit 1 }' "$file")" || return 1
  is_uint "$val" || return 1
  printf '%s\n' "$val"
}
cpu_max_millis() {
  local file="$1/cpu.max" quota period
  [[ -r "$file" ]] || return 1
  read -r quota period <"$file" || return 1
  [[ "$quota" != max ]] || return 1
  is_uint "$quota" && is_uint "$period" && [[ "$period" != 0 ]] || return 1
  printf '%s\n' "$((quota * 1000 / period))"
}
workload_cgroup() {
  local env="$1" cid pid rel
  cid="$(docker ps -q --filter "label=aic.environment_id=$env" --filter "label=aic.role=workload" | awk 'NR==1 {print; exit}')"
  [[ -n "$cid" ]] || return 1
  pid="$(docker inspect -f '{{.State.Pid}}' "$cid")" || return 1
  is_uint "$pid" && [[ "$pid" != 0 ]] || return 1
  rel="$(awk -F: '$1 == "0" { print $3; found = 1 } END { if (!found) exit 1 }' "/proc/$pid/cgroup")" || return 1
  [[ -n "$rel" && -d "/sys/fs/cgroup$rel" ]] || return 1
  printf '%s\n' "/sys/fs/cgroup$rel"
}
conntrack_count() {
  read_uint_file /proc/sys/net/netfilter/nf_conntrack_count
}
lo_rx_packets() {
  local val
  val="$(awk '$1 == "lo:" { print $3; found = 1 } END { if (!found) exit 1 }' /proc/net/dev)" || return 1
  is_uint "$val" || return 1
  printf '%s\n' "$val"
}
cgroup_fd_count() {
  local cg="$1" rel pid cgrel n=0 add
  rel="${cg#/sys/fs/cgroup}"
  [[ -d "$cg" ]] || return 1
  for pid in /proc/[0-9]*; do
    [[ -r "$pid/cgroup" && -d "$pid/fd" ]] || continue
    cgrel="$(awk -F: '$1 == "0" { print $3; exit }' "$pid/cgroup" 2>/dev/null)" || continue
    [[ "$cgrel" == "$rel" ]] || continue
    add="$(ls -1 "$pid/fd" 2>/dev/null | wc -l | tr -d '[:space:]')" || continue
    is_uint "$add" || continue
    n=$((n + add))
  done
  printf '%s\n' "$n"
}
control_answers() {
  local out
  out="$(cli env get "$1" 2>/dev/null | awk 'NR==1 {print $4}')" || return 1
  [[ "$out" == RUNNING ]]
}

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
if ! install -d -m 0700 /var/lib/aic/fw ||
  ! install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft ||
  ! nft -f /var/lib/aic/fw/boot.nft; then
  fail "VG-08 boot nftables policy did not apply"
  echo "measure: $fails failed"
  exit 1
fi

if ! is_uint "${CPU_WEIGHT:-}" || ((CPU_WEIGHT < 1 || CPU_WEIGHT > 10000)); then
  fail "VG-08 lab CPU_WEIGHT is ${CPU_WEIGHT:-missing}"
  echo "measure: $fails failed"
  exit 1
fi

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
sock_file="$base/socks"
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
for row in sqlite3.connect(sys.argv[1], timeout=5).execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))' "$db" "$1"
}

stop_burns() {
  local p
  for p in "${burn_pids[@]+"${burn_pids[@]}"}"; do
    kill "$p" 2>/dev/null || true
  done
  for p in "${burn_pids[@]+"${burn_pids[@]}"}"; do
    wait "$p" 2>/dev/null || true
  done
  burn_pids=()
}
stop_daemon() {
  stop_burns
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  pid=""
}
trap 'stop_daemon; lab_reset' EXIT

"$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17465 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >"$base/aicd.log" 2>&1 &
pid="$!"
if ! until_true 20 test -S "$base/aic.sock"; then
  fail "VG-08 aicd did not listen"
  echo "measure: $fails failed"
  exit 1
fi

ws="$(cli workspace create ms --idempotency-key ms-ws | first_field)"
light="$(cli project create light --workspace "$ws" --idempotency-key ms-light | first_field)"
heavy="$(cli project create heavy --workspace "$ws" --idempotency-key ms-heavy | first_field)"
if [[ -z "$ws" || -z "$light" || -z "$heavy" ]]; then
  fail "VG-08 workspace or project create returned an empty id"
  echo "measure: $fails failed"
  exit 1
fi
# Admission weights stay a VG-13 concern. They are set here only so the
# recorded kernel weights can be compared with two different DRF weights.
if ! cli project budget "$light" --weight 1 >/dev/null || ! cli project budget "$heavy" --weight 2 >/dev/null; then
  fail "VG-08 project budget weights were not stored"
  echo "measure: $fails failed"
  exit 1
fi

start_one() {
  local proj="$1" name="$2" key="$3"
  local env
  env="$(cli env create "$name" --project "$proj" --idempotency-key "$key-env" | first_field)" || return 1
  [[ -n "$env" ]] || return 1
  cli env config "$name" --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key "$key-cfg" >/dev/null || return 1
  cli env start "$name" --project "$proj" --idempotency-key "$key-start" >/dev/null || return 1
  printf '%s\n' "$env"
}
env_l="$(start_one "$light" one ms-l)" || env_l=""
env_h="$(start_one "$heavy" two ms-h)" || env_h=""
ready() {
  [[ -n "$env_l" && -n "$env_h" && "$(cli env get "$env_l" | awk 'NR==1 {print $4}')" == RUNNING && "$(cli env get "$env_h" | awk 'NR==1 {print $4}')" == RUNNING ]]
}
if ! until_true 90 ready; then
  fail "VG-08 the measured environments did not start"
  echo "measure: $fails failed"
  exit 1
fi

cg_l="$(workload_cgroup "$env_l")" || cg_l=""
cg_h="$(workload_cgroup "$env_h")" || cg_h=""
if [[ -z "$cg_l" || -z "$cg_h" ]]; then
  fail "VG-08 workload cgroup path was missing"
  echo "measure: $fails failed"
  exit 1
fi
millis_l="$(cpu_max_millis "$cg_l")" || millis_l=""
millis_h="$(cpu_max_millis "$cg_h")" || millis_h=""
if [[ "$millis_l" != 200 || "$millis_h" != 200 ]]; then
  fail "VG-08 cpu.max millis light=${millis_l:-missing} heavy=${millis_h:-missing}"
  echo "measure: $fails failed"
  exit 1
fi

throttle_l_before="$(cpu_stat "$cg_l" nr_throttled)" || throttle_l_before=""
throttle_h_before="$(cpu_stat "$cg_h" nr_throttled)" || throttle_h_before=""
usage_l_before="$(cpu_stat "$cg_l" usage_usec)" || usage_l_before=""
usage_h_before="$(cpu_stat "$cg_h" usage_usec)" || usage_h_before=""
if [[ -z "$throttle_l_before" || -z "$throttle_h_before" || -z "$usage_l_before" || -z "$usage_h_before" ]]; then
  fail "VG-08 cpu.stat was unreadable before the concurrent load"
  echo "measure: $fails failed"
  exit 1
fi

burn_l="$(cli job run --project "$light" --env one --log-max-bytes 256 --idempotency-key ms-burn-l -- sh -c 'while true; do :; done' | first_field)"
burn_h="$(cli job run --project "$heavy" --env two --log-max-bytes 256 --idempotency-key ms-burn-h -- sh -c 'while true; do :; done' | first_field)"
if [[ -z "$burn_l" || -z "$burn_h" ]] || ! until_true 30 job_is "$burn_l" RUNNING || ! until_true 30 job_is "$burn_h" RUNNING; then
  fail "VG-08 concurrent burn jobs did not reach RUNNING"
  echo "measure: $fails failed"
  exit 1
fi

throttled() {
  local after_l after_h
  after_l="$(cpu_stat "$cg_l" nr_throttled)" || return 1
  after_h="$(cpu_stat "$cg_h" nr_throttled)" || return 1
  [[ "$after_l" -gt "$throttle_l_before" && "$after_h" -gt "$throttle_h_before" ]]
}
if until_true 20 throttled; then
  throttle_l_after="$(cpu_stat "$cg_l" nr_throttled)"
  throttle_h_after="$(cpu_stat "$cg_h" nr_throttled)"
  pass "VG-08 the reserved cpu.max throttled a runnable environment"
  note "VG-08 nr_throttled light ${throttle_l_before}->${throttle_l_after} heavy ${throttle_h_before}->${throttle_h_after}"
else
  fail "VG-08 cpu.stat nr_throttled light=$(cpu_stat "$cg_l" nr_throttled || echo missing) from ${throttle_l_before} heavy=$(cpu_stat "$cg_h" nr_throttled || echo missing) from ${throttle_h_before}"
fi

# FR-97 and ADR-0014: cpu.weight is relative priority between the control slice
# and the workload slice. Both values come from the configured lab CPU_WEIGHT.
control_weight="$(read_uint_file /sys/fs/cgroup/platform.slice/platform-control.slice/cpu.weight)" || control_weight=""
workload_weight="$(read_uint_file /sys/fs/cgroup/platform.slice/platform-workload.slice/cpu.weight)" || workload_weight=""
if [[ "$control_weight" == "$CPU_WEIGHT" && "$workload_weight" == "$CPU_WEIGHT" ]]; then
  pass "VG-08 platform-control and platform-workload cpu.weight match the lab CPU_WEIGHT"
else
  fail "VG-08 sibling cpu.weight control=${control_weight:-missing} workload=${workload_weight:-missing} lab CPU_WEIGHT=$CPU_WEIGHT"
fi

slice_l="/sys/fs/cgroup/platform.slice/platform-workload.slice/platform-workload-${light}.slice"
slice_h="/sys/fs/cgroup/platform.slice/platform-workload.slice/platform-workload-${heavy}.slice"
slice_weight_l="$(read_uint_file "$slice_l/cpu.weight")" || slice_weight_l=""
slice_weight_h="$(read_uint_file "$slice_h/cpu.weight")" || slice_weight_h=""
weight_l="$(read_uint_file "$cg_l/cpu.weight")" || weight_l=""
weight_h="$(read_uint_file "$cg_h/cpu.weight")" || weight_h=""
usage_l="$(cpu_stat "$cg_l" usage_usec)" || usage_l=""
usage_h="$(cpu_stat "$cg_h" usage_usec)" || usage_h=""
if [[ -z "$slice_weight_l" || -z "$slice_weight_h" || -z "$usage_l" || -z "$usage_h" ]]; then
  fail "VG-08 project slice weights or CPU observations were unreadable under concurrent load"
else
  delta_l=$((usage_l - usage_l_before))
  delta_h=$((usage_h - usage_h_before))
  note "VG-08 admission weight light=1 heavy=2"
  note "VG-08 project slice cpu.weight light=${slice_weight_l} heavy=${slice_weight_h}"
  note "VG-08 container cpu.weight light=${weight_l:-missing} heavy=${weight_h:-missing}"
  note "VG-08 cpu usage_usec delta light=${delta_l} heavy=${delta_h}"
  if ((delta_l <= 0 || delta_h <= 0)); then
    fail "VG-08 concurrent load did not advance cpu usage light=${delta_l} heavy=${delta_h}"
  fi
fi
if control_answers "$env_l" && control_answers "$env_h"; then
  pass "VG-08 the control plane answered during concurrent CPU load"
else
  fail "VG-08 the control plane did not answer during concurrent CPU load"
fi

# Combined pressure: CPU, memory, PID, network, log output, FD, and conntrack.
# Limits are the existing reservations, not new numbers. The burn jobs occupy
# the managed-job slot, so they are cancelled before the later jobs start.
if [[ -z "$burn_l" ]] || ! cli job cancel "$burn_l" --idempotency-key ms-burn-l-cancel >/dev/null || ! until_true 45 job_is "$burn_l" CANCELED; then
  fail "VG-10 the light burn job did not cancel before combined pressure"
fi
if [[ -z "$burn_h" ]] || ! cli job cancel "$burn_h" --idempotency-key ms-burn-h-cancel >/dev/null || ! until_true 45 job_is "$burn_h" CANCELED; then
  fail "VG-10 the heavy burn job did not cancel before combined pressure"
fi

data="$(cli storage create --project "$light" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key ms-data)"
data_id="$(echo "$data" | first_field)"
if [[ -z "$data_id" ]] || ! mkdir -p "$base/storage/resources/$data_id/payload" || ! echo kept >"$base/storage/resources/$data_id/payload/kept"; then
  fail "VG-10 could not create the checksummed project file"
  echo "measure: $fails failed"
  exit 1
fi
sum_before="$(sha256sum "$base/storage/resources/$data_id/payload/kept" | awk 'NF {print $1; found=1} END {exit !found}')" || sum_before=""
if [[ -z "$sum_before" ]]; then
  fail "VG-10 could not checksum the project file before combined pressure"
  echo "measure: $fails failed"
  exit 1
fi
extra="$(cli storage create --project "$light" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key ms-extra)"
extra_id="$(echo "$extra" | first_field)"
extra_gen="$(echo "$extra" | awk 'NR==1 {print $4}')"
if [[ -z "$extra_id" ]] || ! is_uint "$extra_gen"; then
  fail "VG-10 extra storage create returned ${extra:-missing}"
  echo "measure: $fails failed"
  exit 1
fi

sleep_job="$(cli job run --project "$light" --env one --log-max-bytes 4096 --idempotency-key ms-sleep -- sleep 300 | first_field)"
if [[ -z "$sleep_job" ]] || ! until_true 30 job_is "$sleep_job" RUNNING; then
  fail "VG-10 could not submit the sleep job"
  sleep_job=""
fi

ct_before="$(conntrack_count)" || ct_before=""
mem_before="$(read_uint_file "$cg_h/memory.current")" || mem_before=""
pids_before="$(read_uint_file "$cg_h/pids.current")" || pids_before=""
fds_before="$(cgroup_fd_count "$cg_h")" || fds_before=""
lo_before="$(lo_rx_packets)" || lo_before=""
usage_press_before="$(cpu_stat "$cg_h" usage_usec)" || usage_press_before=""
# debian:bookworm-slim uses dash. dash rejects exec with a descriptor above 9,
# so the job opens only 3 through 9 and holds CPU, memory, PID, and log pressure
# with POSIX commands that image provides.
press_cmd='i=0; while [ $i -lt 200 ]; do echo line$i; i=$((i+1)); done; exec 3>/dev/null; exec 4>/dev/null; exec 5>/dev/null; exec 6>/dev/null; exec 7>/dev/null; exec 8>/dev/null; exec 9>/dev/null; fill=/tmp/fill; [ -d /dev/shm ] && [ -w /dev/shm ] && fill=/dev/shm/fill; dd if=/dev/zero of=$fill bs=1M count=8 2>/dev/null; n=0; while [ $n -lt 8 ]; do sleep 240 & n=$((n+1)); done; end=$(( $(date +%s) + 240 )); while [ $(date +%s) -lt $end ]; do :; done'
press_job="$(cli job run --project "$heavy" --env two --log-max-bytes 256 --idempotency-key ms-log -- sh -c "$press_cmd" | first_field)"
if [[ -z "$press_job" ]] || ! until_true 30 job_is "$press_job" RUNNING; then
  fail "VG-10 the combined-pressure job did not reach RUNNING"
  press_job=""
fi

# Failed TCP connects do not raise nf_conntrack_count. Hold established
# loopback sockets against a local listener, and keep ping traffic on lo.
python3 - "$sock_file" <<'PY' &
import signal, socket, sys, time
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
path = sys.argv[1]
listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
listener.bind(("127.0.0.1", 0))
listener.listen(128)
port = listener.getsockname()[1]
clients = []
accepted = []
for _ in range(64):
    client = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    client.connect(("127.0.0.1", port))
    peer, _ = listener.accept()
    client.sendall(b"x")
    if peer.recv(1) != b"x":
        raise SystemExit("loopback payload was not delivered")
    clients.append(client)
    accepted.append(peer)
with open(path, "w", encoding="utf-8") as fh:
    fh.write(str(len(clients)))
end = time.time() + 300
while time.time() < end:
    time.sleep(0.5)
PY
burn_pids+=("$!")
ping -i 0.2 127.0.0.1 >"$base/ping.out" 2>&1 &
burn_pids+=("$!")
if ! until_true 15 test -s "$sock_file"; then
  fail "VG-10 socket pressure did not report a count"
fi
lo_moved() {
  local now
  now="$(lo_rx_packets)" || return 1
  is_uint "$lo_before" && ((now > lo_before))
}
if ! until_true 10 lo_moved; then
  fail "VG-10 localhost ping pressure did not run"
fi
if [[ -n "$press_job" ]] && ! until_true 10 job_is "$press_job" RUNNING; then
  fail "VG-10 the combined-pressure job left RUNNING before evidence was sampled"
fi

log_err="$base/press.log.err"
log_out="$base/press.log"
logs_truncated() {
  [[ -n "$press_job" ]] || return 1
  cli job logs "$press_job" >"$log_out" 2>"$log_err" || return 1
  grep -qx truncated "$log_err"
}
if [[ -z "$press_job" ]] || ! until_true 15 logs_truncated; then
  fail "VG-10 could not read the combined-pressure job logs"
fi
if [[ -n "$press_job" ]] && ! logs_truncated; then
  cli job logs "$press_job" >"$log_out" 2>"$log_err" || true
fi

ct_during="$(conntrack_count)" || ct_during=""
mem_during="$(read_uint_file "$cg_h/memory.current")" || mem_during=""
pids_during="$(read_uint_file "$cg_h/pids.current")" || pids_during=""
fds_during="$(cgroup_fd_count "$cg_h")" || fds_during=""
lo_during="$(lo_rx_packets)" || lo_during=""
usage_press_during="$(cpu_stat "$cg_h" usage_usec)" || usage_press_during=""
sock_n="$(read_uint_file "$sock_file")" || sock_n=""
psi_cpu="$(head -n 1 /proc/pressure/cpu 2>/dev/null || true)"
log_bytes=0
[[ -f "$log_out" ]] && log_bytes="$(wc -c <"$log_out" | tr -d '[:space:]')"
note "VG-10 conntrack ${ct_before:-missing}->${ct_during:-missing} sockets=${sock_n:-missing} memory.current ${mem_before:-missing}->${mem_during:-missing} pids.current ${pids_before:-missing}->${pids_during:-missing} fds ${fds_before:-missing}->${fds_during:-missing} lo_rx ${lo_before:-missing}->${lo_during:-missing} cpu usage ${usage_press_before:-missing}->${usage_press_during:-missing} log_bytes=${log_bytes} psi=${psi_cpu:-missing}"

pressure_ok=1
if [[ -z "$press_job" ]] || ! job_is "$press_job" RUNNING; then
  pressure_ok=0
fi
if ! is_uint "$usage_press_before" || ! is_uint "$usage_press_during" || ((usage_press_during <= usage_press_before)); then
  pressure_ok=0
fi
if ! is_uint "$mem_before" || ! is_uint "$mem_during" || ((mem_during <= mem_before)); then
  pressure_ok=0
fi
if ! is_uint "$pids_before" || ! is_uint "$pids_during" || ((pids_during <= pids_before)); then
  pressure_ok=0
fi
if ! is_uint "$fds_before" || ! is_uint "$fds_during" || ((fds_during <= fds_before)); then
  pressure_ok=0
fi
if ! is_uint "$log_bytes" || ((log_bytes == 0 || log_bytes > 256)); then
  pressure_ok=0
fi
if ! grep -qx truncated "$log_err" 2>/dev/null; then
  pressure_ok=0
fi
if ! is_uint "$sock_n" || ((sock_n < 32)); then
  pressure_ok=0
fi
if ! is_uint "$lo_before" || ! is_uint "$lo_during" || ((lo_during <= lo_before)); then
  pressure_ok=0
fi
if ! is_uint "$ct_before" || ! is_uint "$ct_during" || ((ct_during <= ct_before)); then
  pressure_ok=0
fi
if [[ "$pressure_ok" == 1 ]]; then
  pass "VG-10 combined CPU, memory, log, FD, network, and conntrack pressure was observed"
else
  fail "VG-10 combined pressure evidence was incomplete"
fi
if [[ -n "$env_l" ]] && control_answers "$env_l"; then
  pass "VG-10 the control plane answered during combined pressure"
else
  fail "VG-10 the control plane did not answer during combined pressure"
fi

if [[ -n "$sleep_job" ]]; then
  if ! cli job cancel "$sleep_job" --idempotency-key ms-cancel >/dev/null; then
    fail "VG-10 cancel request failed during combined pressure"
  elif until_true 45 job_is "$sleep_job" CANCELED; then
    pass "VG-10 cancel finished during combined pressure"
  else
    fail "VG-10 cancel stayed $(cli job get "$sleep_job" 2>/dev/null | awk 'NR==1 {print $2}')"
  fi
else
  fail "VG-10 could not submit the sleep job"
fi
purged="$(cli storage delete "$extra_id" --project "$light" --generation "$extra_gen" --idempotency-key ms-del 2>/dev/null)" || purged=""
if [[ "$(echo "$purged" | awk 'NR==1 {print $3}')" == PURGED ]]; then
  pass "VG-10 storage delete finished during combined pressure"
else
  fail "VG-10 storage delete returned ${purged:-missing}"
fi
if [[ -f "$base/storage/resources/$data_id/payload/kept" ]]; then
  sum_after="$(sha256sum "$base/storage/resources/$data_id/payload/kept" | awk 'NF {print $1; found=1} END {exit !found}')" || sum_after=""
  if [[ -n "$sum_after" && "$sum_after" == "$sum_before" ]]; then
    pass "VG-10 combined pressure left no unexpected project-file rewrite"
  else
    fail "VG-10 project file checksum changed"
  fi
else
  fail "VG-10 the checksummed project file disappeared"
fi
if [[ -n "$press_job" ]] && ! job_terminal "$press_job"; then
  if ! cli job cancel "$press_job" --idempotency-key ms-press-cancel >/dev/null; then
    fail "VG-10 the combined-pressure job cancel request failed"
  fi
  until_true 45 job_terminal "$press_job" || fail "VG-10 the combined-pressure job stayed $(cli job get "$press_job" 2>/dev/null | awk 'NR==1 {print $2}')"
fi
stop_burns

echo "measure: $fails failed"
[[ "$fails" == 0 ]]
