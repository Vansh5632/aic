#!/usr/bin/env bash
# Guest half of the Stage 8 power-cut checks. The host destroys the VM between
# setup and recover. Disk is kept. Lab VM only.
set -u

cmd="${1:-}"
dir="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$dir/lib.sh"
base="${M9B_POWER_BASE:-/var/lib/aic/m9b-power}"
# ADR-0015 CheckExportRoot refuses an export root on the storage filesystem.
# /var/lib/aic is the XFS data disk; /var/tmp is the guest root disk.
# The import source also lives on /var/tmp. Same-filesystem XFS copy_file_range
# can reflink, which finished the retry7 import before the power cut.
exports="${M9B_POWER_EXPORTS:-/var/tmp/aic-m9b-power-exports}"
imports="${M9B_POWER_IMPORTS:-/var/tmp/aic-m9b-power-import}"
image=debian:bookworm-slim
aicd="$dir/aicd"
aic="$dir/aic"
pid=""
paused=0
cut_ready=0

if [[ "$(id -u)" != 0 ]]; then
  echo "FAIL power-loss gate must run as root"
  exit 1
fi

pid_is_aicd() {
  local p="${1:-}"
  [[ -n "$p" && -r "/proc/$p/cmdline" ]] || return 1
  kill -0 "$p" 2>/dev/null || return 1
  tr '\0' ' ' <"/proc/$p/cmdline" | grep -Fq -- "$aicd"
}

# The test daemon is the process whose cmdline names this script's aicd and db.
known_test_aicd() {
  local p="${1:-}" cmd
  pid_is_aicd "$p" || return 1
  cmd="$(tr '\0' ' ' <"/proc/$p/cmdline")"
  [[ "$cmd" == *"$aicd"* && "$cmd" == *"--db $base/aic.db"* && "$cmd" == *"--socket $base/aic.sock"* ]]
}

known_pid() {
  local p="${pid:-}"
  if [[ -z "$p" && -f "$base/aicd.pid" ]]; then
    p="$(tr -d '[:space:]' <"$base/aicd.pid")"
  fi
  [[ -n "$p" ]] || return 1
  printf '%s\n' "$p"
}

proc_state() {
  local p="${1:-}"
  [[ -n "$p" && -r "/proc/$p/stat" ]] || return 1
  sed 's/.*) //' "/proc/$p/stat" | awk '{print $1}'
}

daemon_stopped() {
  local p="${1:-}"
  known_test_aicd "$p" || return 1
  [[ "$(proc_state "$p")" == T ]]
}

resume_known_aicd() {
  local p
  p="$(known_pid || true)"
  if [[ -n "$p" ]] && known_test_aicd "$p"; then
    kill -CONT "$p" 2>/dev/null || true
  fi
  paused=0
}

# A stopped process does not take SIGTERM until it is continued.
kill_test_processes() {
  local p c
  p="$(known_pid || true)"
  if [[ -n "$p" ]] && pid_is_aicd "$p"; then
    kill -CONT "$p" 2>/dev/null || true
    kill -KILL "$p" 2>/dev/null || true
  fi
  if [[ -f "$base/create.pid" ]]; then
    c="$(tr -d '[:space:]' <"$base/create.pid")"
    if [[ -n "$c" && -r "/proc/$c/cmdline" ]] && kill -0 "$c" 2>/dev/null &&
      tr '\0' ' ' <"/proc/$c/cmdline" | grep -Fq -- "$aic"; then
      kill -CONT "$c" 2>/dev/null || true
      kill -KILL "$c" 2>/dev/null || true
    fi
  fi
  paused=0
}

stop_known_aicd() {
  local p
  p="$(known_pid)" || return 1
  pid="$p"
  known_test_aicd "$p" || return 1
  kill -STOP "$p" || return 1
  paused=1
  for _ in $(seq 1 50); do
    if daemon_stopped "$p"; then
      return 0
    fi
    if ! pid_is_aicd "$p"; then
      return 1
    fi
    sleep 0.05
  done
  return 1
}

release_paused_on_exit() {
  if [[ "$paused" -eq 1 && "$cut_ready" -eq 0 ]]; then
    resume_known_aicd
  fi
}
trap release_paused_on_exit EXIT

daemon_ready() {
  pid_is_aicd "${pid:-}" || return 1
  daemon_stopped "${pid:-}" && return 1
  [[ -S "$base/aic.sock" ]] || return 1
  cli workspace list >/dev/null 2>&1
}

start_daemon() {
  local old=""
  if daemon_ready; then
    return 0
  fi
  if [[ -f "$base/aicd.pid" ]]; then
    old="$(cat "$base/aicd.pid")"
    if pid_is_aicd "$old"; then
      pid="$old"
      for _ in $(seq 1 50); do
        if daemon_ready; then
          return 0
        fi
        sleep 0.1
      done
      return 1
    fi
  fi
  pid=""
  rm -f "$base/aic.sock"
  setsid "$aicd" \
    --socket "$base/aic.sock" --db "$base/aic.db" --migrations "$dir/migrations" \
    --launcher "$dir/aic-launcher" --job-uid 65534 --job-gid 65534 \
    --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17466 --ca-dir "$base/ca" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --storage-root "$base/storage" --import-root "$imports" --export-root "$exports" --git-clone-timeout 60s \
    "${LAB_ARGS[@]}" \
    >"$base/aicd.out" 2>&1 < /dev/null &
  pid="$!"
  echo "$pid" > "$base/aicd.pid"
  for _ in $(seq 1 50); do
    if daemon_ready; then
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

cli() { "$aic" --socket "$base/aic.sock" "$@"; }

certs_damaged() {
  local found=0 file
  if [[ ! -d "$base/ca" ]]; then
    return 0
  fi
  while IFS= read -r file; do
    found=1
    if [[ ! -s "$file" ]]; then
      return 0
    fi
  done < <(find "$base/ca" -type f \( -name '*.crt' -o -name '*.key' \))
  [[ "$found" -eq 1 ]] && return 1
  return 0
}
db_query() {
  python3 - "$base/aic.db" "$@" <<'PY'
import sqlite3, sys
con = sqlite3.connect(sys.argv[1], timeout=5)
row = con.execute(sys.argv[2], sys.argv[3:]).fetchone()
print("" if row is None or row[0] is None else row[0])
PY
}
export_state() {
  db_query "select state from backup_exports where name = ?" "$1"
}
export_id() {
  db_query "select id from backup_exports where name = ?" "$1"
}
resource_state() {
  db_query "select state from storage_resources where id = ?" "$1"
}
staging_id() {
  local d
  for d in "$base/storage/staging/"*; do
    [[ -d "$d" ]] || continue
    basename "$d"
    return 0
  done
  return 1
}
prepare_export_root() {
  mkdir -m 0700 "$exports"
  if [[ "$(stat -c %d "$base/storage")" == "$(stat -c %d "$exports")" ]]; then
    echo "FAIL export root is on the same filesystem as the storage root"
    return 1
  fi
}
prepare_import_root() {
  mkdir -m 0700 "$imports"
  mkdir -p "$imports/src"
  if [[ "$(stat -c %d "$base/storage")" == "$(stat -c %d "$imports")" ]]; then
    echo "FAIL import root is on the same filesystem as the storage root"
    return 1
  fi
}
file_size() {
  stat -c %s "$1" 2>/dev/null || echo 0
}
# True when dest is missing a source file or a dest file is still shorter.
payload_copy_incomplete() {
  local src="$1" dst="$2" file rel
  [[ -d "$src" && -d "$dst" ]] || return 1
  while IFS= read -r file; do
    rel="${file#"$src"/}"
    if [[ ! -e "$dst/$rel" ]]; then
      return 0
    fi
    if [[ -f "$file" && -f "$dst/$rel" ]] &&
      [[ "$(file_size "$dst/$rel")" -lt "$(file_size "$file")" ]]; then
      return 0
    fi
  done < <(find "$src" -type f)
  return 1
}
dest_tree_bytes() {
  local dst="$1" file total=0
  [[ -d "$dst" ]] || { echo 0; return; }
  while IFS= read -r file; do
    total=$((total + $(file_size "$file")))
  done < <(find "$dst" -type f)
  echo "$total"
}
db_text() {
  local i out=""
  for i in $(seq 1 8); do
    out="$(db_query "$@" 2>/dev/null || true)"
    if [[ -n "$out" ]]; then
      printf '%s\n' "$out"
      return 0
    fi
    sleep 0.1
  done
  return 1
}
# Import is in the cut window only while staging holds partial bytes.
import_copy_in_progress() {
  local res="$1" dest_blob="$2" src_size="$3" dest_size state="${4:-}"
  [[ -n "$res" && -e "$dest_blob" && ! -e "$base/storage/resources/$res" ]] || return 1
  [[ ! -s "$base/create.out" ]] || return 1
  dest_size="$(file_size "$dest_blob")"
  [[ "$dest_size" -gt 0 && "$dest_size" -lt "$src_size" ]] || return 1
  if [[ -z "$state" ]]; then
    state="$(resource_state "$res")"
  fi
  [[ "$state" == PROVISIONING ]]
}
backup_copy_in_progress() {
  local src="$1" dst="$2" state="${3:-}"
  [[ -d "$dst" ]] || return 1
  [[ ! -f "$exports/cutcopy/manifest.json" ]] || return 1
  payload_copy_incomplete "$src" "$dst" || return 1
  [[ "$(dest_tree_bytes "$dst")" -gt 0 ]] || return 1
  if [[ -z "$state" ]]; then
    state="$(export_state cutcopy)"
  fi
  [[ "$state" == CAPTURING ]]
}

case "$cmd" in
setup-import)
  kill_test_processes
  sleep 0.2
  rm -rf "$base" "$exports" "$imports"
  mkdir -p "$base"
  mkdir -m 0700 "$base/storage" "$base/ca"
  if ! prepare_export_root; then
    exit 1
  fi
  if ! prepare_import_root; then
    exit 1
  fi
  dd if=/dev/urandom of="$imports/src/blob" bs=1M count=512 conv=fsync status=none
  sha256sum "$imports/src/blob" | awk '{print $1}' > "$base/source.sha"
  sync -f "$base/source.sha" "$imports/src/blob"
  if ! start_daemon; then
    echo "FAIL aicd did not listen"
    cat "$base/aicd.out"
    exit 1
  fi
  ws="$(cli workspace create lab --idempotency-key pw-ws | awk '{print $1}')"
  proj="$(cli project create demo --workspace "$ws" --idempotency-key pw-proj | awk '{print $1}')"
  echo "$proj" > "$base/project"
  sync -f "$base/project"
  setsid "$aic" --socket "$base/aic.sock" storage create --project "$proj" --kind SOURCE_TREE --import "$imports/src" --bytes 2147483648 --inodes 10000 --idempotency-key pw-res \
    >"$base/create.out" 2>"$base/create.err" < /dev/null &
  echo "$!" > "$base/create.pid"
  src_size="$(file_size "$imports/src/blob")"
  for _ in $(seq 1 200); do
    res="$(staging_id || true)"
    dest_blob="$base/storage/staging/$res/payload/blob"
    if [[ -n "$res" && -e "$dest_blob" && ! -e "$base/storage/resources/$res" && ! -s "$base/create.out" ]]; then
      dest_size="$(file_size "$dest_blob")"
      if [[ "$dest_size" -ge "$src_size" ]]; then
        echo "FAIL import finished before the power cut window"
        cat "$base/create.out" "$base/create.err"
        exit 1
      fi
      if [[ "$dest_size" -eq 0 ]]; then
        sleep 0.1
        continue
      fi
      if ! kill -0 "$(cat "$base/create.pid")" 2>/dev/null || ! pid_is_aicd "$pid"; then
        echo "FAIL import copy stopped before the power cut"
        cat "$base/aicd.out" "$base/create.err"
        exit 1
      fi
      if ! import_copy_in_progress "$res" "$dest_blob" "$src_size"; then
        echo "FAIL import copy was not PROVISIONING, state=$(resource_state "$res")"
        exit 1
      fi
      # Freeze the known test daemon so the copy cannot finish before the host cut.
      if ! stop_known_aicd; then
        echo "FAIL could not stop the test aicd during the import copy"
        cat "$base/aicd.out" "$base/create.err"
        exit 1
      fi
      dest_size="$(file_size "$dest_blob")"
      sleep 0.1
      dest_size_after="$(file_size "$dest_blob")"
      if [[ "$dest_size_after" -ge "$src_size" ]] || ! import_copy_in_progress "$res" "$dest_blob" "$src_size" "$(db_text "select state from storage_resources where id = ?" "$res" || true)"; then
        echo "FAIL import finished before the power cut window"
        cat "$base/create.out" "$base/create.err"
        exit 1
      fi
      if [[ "$dest_size_after" -ne "$dest_size" ]]; then
        echo "FAIL import copy continued after the test aicd was stopped"
        exit 1
      fi
      if ! daemon_stopped "$pid"; then
        echo "FAIL test aicd was not stopped before the power cut"
        exit 1
      fi
      state="$(db_text "select state from storage_resources where id = ?" "$res" || true)"
      echo "$res" > "$base/resource"
      echo "$state" > "$base/import.state"
      sync -f "$base/resource" "$base/import.state"
      echo "PHASE copying"
      cut_ready=1
      exit 0
    fi
    if [[ -s "$base/create.out" ]]; then
      echo "FAIL import finished before the power cut window"
      cat "$base/create.out"
      exit 1
    fi
    sleep 0.1
  done
  echo "FAIL import did not reach staging"
  cat "$base/aicd.out" "$base/create.err"
  exit 1
  ;;
recover-import)
  if certs_damaged; then
    echo "FAIL a certificate or key was empty or missing after the power cut"
    exit 1
  fi
  if [[ ! -s "$base/source.sha" || ! -s "$base/project" || ! -s "$base/resource" || ! -s "$base/import.state" ]]; then
    echo "FAIL durable power-loss metadata was missing after the cut"
    exit 1
  fi
  want_res="$(cat "$base/resource")"
  pre_state="$(resource_state "$want_res")"
  if [[ "$(cat "$base/import.state")" != PROVISIONING || "$pre_state" != PROVISIONING ]]; then
    echo "FAIL import was not PROVISIONING after the power cut, state=${pre_state:-missing}"
    exit 1
  fi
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
    got="$(cli storage get "$want_res" 2>/dev/null || true)"
    res="$(awk 'NR==1 {print $1}' <<<"$got")"
    state="$(awk 'NR==1 {print $3}' <<<"$got")"
    if [[ "$state" == "READY" || "$state" == "RECOVERY_REQUIRED" || "$state" == "PROVISION_FAILED" ]]; then
      break
    fi
    sleep 0.5
  done
  if [[ -z "$res" ]]; then
    echo "FAIL resource id was missing"
    cat "$base/aicd.out"
    exit 1
  fi
  if [[ "$res" != "$want_res" ]]; then
    echo "FAIL recovered resource id $res, want $want_res"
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
    echo "PASS ADR-0007 gate 7 power loss resumed the import and the payload checksum matches"
  elif [[ "$state" == "RECOVERY_REQUIRED" ]]; then
    if [[ -f "$payload" && ! -s "$payload" ]]; then
      echo "FAIL recovery replaced the payload with an empty file"
      exit 1
    fi
    echo "PASS ADR-0007 gate 7 power loss left the same resource RECOVERY_REQUIRED"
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
    echo "PASS ADR-0007 gate 7 the resource id was not replaced"
  else
    echo "FAIL storage_resources rows=$rows"
    exit 1
  fi
  ;;
setup-backup)
  if ! start_daemon; then
    echo "FAIL aicd did not listen for the backup power cut"
    cat "$base/aicd.out"
    exit 1
  fi
  if [[ ! -s "$base/project" || ! -s "$base/resource" ]]; then
    echo "FAIL project id was missing before the backup power cut"
    exit 1
  fi
  if [[ ! -d "$exports" ]]; then
    echo "FAIL export root was missing before the backup power cut"
    exit 1
  fi
  proj="$(cat "$base/project")"
  # A large payload makes the copy window observable.
  res="$(cat "$base/resource")"
  listed="$(cli storage get "$res" | awk 'NR==1 {print $1}')"
  state="$(cli storage get "$res" | awk 'NR==1 {print $3}')"
  if [[ "$listed" != "$res" ]]; then
    echo "FAIL backup power cut resource id ${listed:-missing}, want $res"
    exit 1
  fi
  if [[ "$state" != READY ]]; then
    echo "FAIL backup power cut needs a READY resource, state=${state:-missing}"
    exit 1
  fi
  if [[ -n "$res" && -d "$base/storage/resources/$res/payload" ]]; then
    # Cross-filesystem copy of this payload is the backup cut window.
    dd if=/dev/urandom of="$base/storage/resources/$res/payload/more" bs=1M count=1024 conv=fsync status=none || true
  fi
  # The CLI polls for AVAILABLE while the daemon copies the payload.
  setsid "$aic" --socket "$base/aic.sock" backup create cutcopy >"$base/backup.out" 2>"$base/backup.err" < /dev/null &
  src_payload="$base/storage/resources/$res/payload"
  dest_payload="$exports/cutcopy/resources/$res/payload"
  for _ in $(seq 1 400); do
    state="$(export_state cutcopy)"
    if backup_copy_in_progress "$src_payload" "$dest_payload"; then
      if ! pid_is_aicd "$pid"; then
        echo "FAIL backup copy stopped before the power cut"
        cat "$base/aicd.out" "$base/backup.err"
        exit 1
      fi
      if ! stop_known_aicd; then
        echo "FAIL could not stop the test aicd during the backup copy"
        cat "$base/aicd.out" "$base/backup.err"
        exit 1
      fi
      dest_bytes="$(dest_tree_bytes "$dest_payload")"
      sleep 0.1
      dest_bytes_after="$(dest_tree_bytes "$dest_payload")"
      if [[ -f "$exports/cutcopy/manifest.json" ]] || ! backup_copy_in_progress "$src_payload" "$dest_payload" "$(db_text "select state from backup_exports where name = ?" cutcopy || true)"; then
        echo "FAIL backup finished before the power cut window"
        cat "$base/backup.out" "$base/backup.err"
        exit 1
      fi
      if [[ "$dest_bytes_after" -ne "$dest_bytes" ]]; then
        echo "FAIL backup copy continued after the test aicd was stopped"
        exit 1
      fi
      if ! daemon_stopped "$pid"; then
        echo "FAIL test aicd was not stopped before the backup power cut"
        exit 1
      fi
      state="$(db_text "select state from backup_exports where name = ?" cutcopy || true)"
      if [[ "$state" != CAPTURING ]]; then
        echo "FAIL backup left CAPTURING before the power cut, state=${state:-missing}"
        exit 1
      fi
      echo "$(db_text "select id from backup_exports where name = ?" cutcopy)" > "$base/export.id"
      echo "$state" > "$base/export.state"
      sync -f "$base/export.id" "$base/export.state"
      echo "PHASE backup-copy"
      cut_ready=1
      exit 0
    fi
    if [[ "$state" == FAILED ]]; then
      echo "FAIL backup failed before the power cut"
      cat "$base/backup.err"
      exit 1
    fi
    if [[ "$state" == AVAILABLE ]]; then
      echo "FAIL backup finished before the power cut window"
      cat "$base/backup.out" "$base/backup.err"
      exit 1
    fi
    sleep 0.1
  done
  echo "FAIL backup copy did not start"
  cat "$base/aicd.out" "$base/backup.err"
  exit 1
  ;;
recover-backup)
  if certs_damaged; then
    echo "FAIL a certificate or key was empty or missing after the backup power cut"
    exit 1
  fi
  if [[ ! -s "$base/export.id" || ! -s "$base/export.state" ]]; then
    echo "FAIL durable backup power-loss metadata was missing after the cut"
    exit 1
  fi
  want_export="$(cat "$base/export.id")"
  pre_state="$(export_state cutcopy)"
  pre_id="$(export_id cutcopy)"
  if [[ "$(cat "$base/export.state")" != CAPTURING || "$pre_id" != "$want_export" ]]; then
    echo "FAIL interrupted export identity ${pre_id:-missing}, want $want_export"
    exit 1
  fi
  if [[ "$pre_state" == AVAILABLE ]]; then
    echo "FAIL backup finished before the power cut, state=AVAILABLE"
    exit 1
  fi
  if [[ "$pre_state" != CAPTURING && "$pre_state" != VERIFYING ]]; then
    echo "FAIL interrupted export was not in progress after the power cut, state=${pre_state:-missing}"
    exit 1
  fi
  if ! start_daemon; then
    echo "FAIL aicd did not listen after the backup power cut"
    cat "$base/aicd.out"
    exit 1
  fi
  state="$(export_state cutcopy)"
  if [[ "$(export_id cutcopy)" != "$want_export" ]]; then
    echo "FAIL recovered export id $(export_id cutcopy), want $want_export"
    exit 1
  fi
  if [[ "$state" == AVAILABLE ]]; then
    if [[ ! -f "$exports/cutcopy/manifest.json" ]]; then
      echo "FAIL interrupted export is AVAILABLE without a manifest"
      exit 1
    fi
    echo "PASS ADR-0007 gate 7 the interrupted export finished AVAILABLE"
  elif [[ "$state" == FAILED ]]; then
    echo "PASS ADR-0007 gate 7 the interrupted export was not left falsely AVAILABLE"
  else
    echo "FAIL interrupted export state ${state:-missing}"
    exit 1
  fi
  barrier="$(python3 - "$base/aic.db" <<'PY'
import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute("select closed from maintenance_barrier where id = 1").fetchone()[0])
PY
)"
  if [[ "$barrier" != 0 ]]; then
    echo "FAIL maintenance barrier stayed closed after the backup power cut"
    exit 1
  fi
  if cli backup create after-cut >/tmp/aic-m9b-after-cut.txt 2>&1; then
    echo "PASS ADR-0007 gate 7 a later export succeeded after the power cut"
  else
    echo "FAIL a later export failed after the power cut"
    cat /tmp/aic-m9b-after-cut.txt
    exit 1
  fi
  ;;
cleanup)
  kill_test_processes
  rm -rf "$base" "$exports" "$imports"
  ;;
*)
  echo "usage: powerloss.sh setup-import|recover-import|setup-backup|recover-backup|cleanup" >&2
  exit 2
  ;;
esac
