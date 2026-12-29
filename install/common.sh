# Shared helpers for the production installer. Source this file.
# Configuration files are parsed. They are never sourced or evaluated.

aic_die() {
  echo "$*" >&2
  exit 1
}

aic_set_paths() {
  LIB="${AIC_PREFIX}/usr/lib/aic"
  ETC="${AIC_PREFIX}/etc/aic"
  VAR="${AIC_PREFIX}/var/lib/aic"
  PLATFORM="$VAR/platform"
  RUNDIR="${AIC_PREFIX}/run/aic"
  UNITDIR="${AIC_PREFIX}/etc/systemd/system"
  BINDIR="${AIC_PREFIX}/usr/bin"
  FWDIR="$VAR/fw"
}

aic_check_root_override() {
  [[ "$AIC_ROOT" == /* ]] || aic_die "AIC_ROOT must be an absolute path"
  [[ "$AIC_ROOT" != / ]] || aic_die "AIC_ROOT must not be /"
  case "$AIC_ROOT" in
    /usr|/usr/*|/etc|/etc/*|/var|/var/*|/run|/run/*|/bin|/bin/*|/sbin|/sbin/*)
      aic_die "AIC_ROOT must not point at a real system path"
      ;;
  esac
  AIC_PREFIX="$AIC_ROOT"
}

aic_init_paths() {
  if [[ -n "${AIC_ROOT:-}" ]]; then
    aic_check_root_override
  else
    AIC_PREFIX=""
    if [[ "$(id -u)" != 0 ]]; then
      aic_die "this command must run as root"
    fi
  fi
  aic_set_paths
}

# Gateway start may run as aic-gateway. It does not require root.
aic_init_paths_user() {
  if [[ -n "${AIC_ROOT:-}" ]]; then
    aic_check_root_override
  else
    AIC_PREFIX=""
  fi
  aic_set_paths
}

# load_env FILE fills AIC_ENV. A value is the rest of the line after the first
# equals sign. Quotes are stripped. Nothing in the value is executed.
load_env() {
  local file="$1" line key val
  [[ -f "$file" ]] || aic_die "missing configuration $file"
  AIC_ENV_KEYS=()
  declare -gA AIC_ENV=()
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ -z "$line" || "$line" == \#* ]] && continue
    [[ "$line" == *=* ]] || aic_die "configuration line is not KEY=VALUE: $line"
    key="${line%%=*}"
    val="${line#*=}"
    [[ "$key" =~ ^[A-Z][A-Z0-9_]*$ ]] || aic_die "configuration key $key is not valid"
    if [[ "$val" == \"*\" && "$val" == *\" ]]; then
      val="${val:1:${#val}-2}"
    elif [[ "$val" == \'*\' && "$val" == *\' ]]; then
      val="${val:1:${#val}-2}"
    fi
    AIC_ENV["$key"]="$val"
    AIC_ENV_KEYS+=("$key")
  done <"$file"
}

env_get() {
  local key="$1"
  printf '%s' "${AIC_ENV[$key]-}"
}

require_keys() {
  local key
  for key in "$@"; do
    if [[ -z "${AIC_ENV[$key]-}" ]]; then
      aic_die "$key is required"
    fi
  done
}

AICD_REQUIRED_KEYS=(
  SOCKET DB MIGRATIONS LAUNCHER SIDECAR CA_DIR STORAGE_ROOT IMPORT_ROOT
  FIREWALL_HELPER FIREWALL_DIR GATEWAY_SOCKET GATEWAY_UID GATEWAY_GID
  JOB_CANCEL_GRACE RUNTIME_STOP_GRACE TERMINATION_VERIFY JOB_UID JOB_GID
  SIDECAR_IMAGE SIDECAR_CPU_MILLIS SIDECAR_MEMORY_BYTES SIDECAR_PIDS
  SIDECAR_REDIAL SIDECAR_CERT_LIFETIME SIDECAR_CERT_RENEW_BEFORE CONTROL_PORT GIT_CLONE_TIMEOUT
  REMAP_USER PROJECT_UID_BASE PROJECT_GID_BASE PROJECT_ID_COUNT
  WORKLOAD_CPU_MILLIS WORKLOAD_MEMORY_BYTES WORKLOAD_PIDS WORKLOAD_SWAP_BYTES
  CONTROL_CPU_MILLIS CONTROL_MEMORY_BYTES CONTROL_PIDS CONTROL_SWAP_BYTES
  HEADROOM_MEMORY_BYTES CONTROL_MEMORY_LOW_BYTES CPU_WEIGHT
  CPU_OVERCOMMIT_NUMERATOR CPU_OVERCOMMIT_DENOMINATOR
  STORAGE_BYTE_POOL STORAGE_INODE_POOL
  PSI_CPU_HIGH PSI_CPU_LOW PSI_MEMORY_HIGH PSI_MEMORY_LOW PSI_IO_HIGH PSI_IO_LOW
  PSI_SAMPLE PSI_SUSTAIN PSI_RECOVERY
  NETWORK_POOL NETWORK_PREFIX FW_BRIDGE_PREFIX
  PROBE_INTERVAL PROBE_TIMEOUT PROBE_SUCCESS_THRESHOLD PROBE_FAILURE_THRESHOLD
  PROBE_FRESHNESS PROBE_CONCURRENCY PROBE_BODY_LIMIT PROBE_IDENTITY PROBE_CGROUP
  RECONCILE_PERIOD APPROVED_RESOLVER
  FW_INET_TABLE FW_INET_CHAIN FW_INET_PRIORITY
  FW_BRIDGE_TABLE FW_BRIDGE_CHAIN FW_BRIDGE_PRIORITY
  FW_BOOT_INET_TABLE FW_BOOT_BRIDGE_TABLE FW_BOOT_PRIORITY
  FW_QUARANTINE_INET_TABLE FW_QUARANTINE_BRIDGE_TABLE FW_QUARANTINE_PRIORITY
  DRIFT_INTERVAL DRIFT_TIMEOUT DRIFT_STALE_LIMIT
  NETWORK_REMOVE_TIMEOUT
  EXPOSURE_PORT_MIN EXPOSURE_PORT_MAX EXPOSURE_DRAIN_DEADLINE
  EXPOSURE_CONNECT_TIMEOUT EXPOSURE_IDLE_TIMEOUT EXPOSURE_GRANT_LEASE
  EXPOSURE_BUFFER_BYTES GATEWAY_UNIT
  TERMINAL_HANGUP_GRACE TERMINAL_MAX_PER_ENVIRONMENT TERMINAL_MAX_MESSAGE_BYTES
)

GATEWAY_REQUIRED_KEYS=(
  CONTROL_SOCKET CONNECT_TIMEOUT IDLE_TIMEOUT BUFFER_BYTES
)

PROGRAMS=(aicd aic aic-fw aic-sidecar aic-gateway aic-launcher)

flag_for_key() {
  local key="$1"
  printf '%s' "$key" | tr 'A-Z_' 'a-z-'
}

docker_ps() {
  local output status
  set +e
  output="$(docker ps "$@" 2>&1)"
  status=$?
  set -e
  if [[ "$status" -ne 0 ]]; then
    aic_die "docker ps failed: $output"
  fi
  printf '%s' "$output"
}

refuse_running_containers() {
  local ids
  ids="$(docker_ps -q --filter label=aic.environment_id)"
  if [[ -n "$ids" ]]; then
    aic_die "a labelled AIC container is running"
  fi
}

require_inactive() {
  local unit="$1" state status
  set +e
  state="$(systemctl is-active "$unit" 2>/dev/null)"
  status=$?
  set -e
  case "$state" in
    inactive|failed)
      return 0
      ;;
    unknown)
      if systemctl cat "$unit" >/dev/null 2>&1; then
        aic_die "$unit is unknown"
      fi
      return 0
      ;;
    *)
      aic_die "$unit is not inactive: ${state:-empty} (status $status)"
      ;;
  esac
}

stop_aic_services() {
  systemctl stop aic-gateway.service || true
  systemctl stop aicd.service || true
  require_inactive aic-gateway.service
  require_inactive aicd.service
}

device_of() {
  stat -c '%d' "$1"
}

mount_of() {
  local path="$1" target
  if command -v findmnt >/dev/null; then
    target="$(findmnt -n -o TARGET --target "$path" 2>/dev/null || true)"
    if [[ -n "$target" ]]; then
      printf '%s' "$target"
      return 0
    fi
  fi
  df -P "$path" | awk 'NR==2 { print $NF }'
}

WRAPPERS=(aicd-start aic-gateway-start common.sh aic-fw-boot)

listed_in_sums() {
  local sums="$1" name="$2"
  grep -Eq "[[:space:]]${name}$" "$sums"
}

validate_release() {
  local src="$1" name sql
  [[ -d "$src" ]] || aic_die "release directory $src is missing"
  for name in "${PROGRAMS[@]}"; do
    [[ -f "$src/$name" ]] || aic_die "release is missing $name"
  done
  for name in "${WRAPPERS[@]}"; do
    [[ -f "$src/$name" ]] || aic_die "release is missing $name"
  done
  [[ -f "$src/release" ]] || aic_die "release is missing release"
  [[ -f "$src/SHA256SUMS" ]] || aic_die "release is missing SHA256SUMS"
  local sql_count=0
  shopt -s nullglob
  for sql in "$src/migrations/"*.sql; do
    sql_count=$((sql_count + 1))
    name="migrations/$(basename "$sql")"
    listed_in_sums "$src/SHA256SUMS" "$name" || aic_die "SHA256SUMS does not list $name"
  done
  shopt -u nullglob
  [[ "$sql_count" -gt 0 ]] || aic_die "release has no migration"
  for name in "${PROGRAMS[@]}" "${WRAPPERS[@]}" release; do
    listed_in_sums "$src/SHA256SUMS" "$name" || aic_die "SHA256SUMS does not list $name"
  done
  ( cd "$src" && sha256sum -c SHA256SUMS ) >/dev/null || aic_die "release SHA256SUMS do not match"
}

require_previous() {
  local prev="$1" name sql_count=0 sql
  for name in "${PROGRAMS[@]}"; do
    [[ -x "$prev/$name" ]] || aic_die "previous $name is missing"
  done
  for name in "${WRAPPERS[@]}"; do
    [[ -f "$prev/$name" ]] || aic_die "previous $name is missing"
  done
  [[ -d "$prev/migrations" ]] || aic_die "previous migrations are missing"
  shopt -s nullglob
  for sql in "$prev/migrations/"*.sql; do
    sql_count=$((sql_count + 1))
  done
  shopt -u nullglob
  [[ "$sql_count" -gt 0 ]] || aic_die "previous migrations are missing"
}

install_rename() {
  local src="$1" dest="$2" mode="$3"
  local tmp="${dest}.new"
  [[ ! -e "$tmp" ]] || return 1
  install -m "$mode" "$src" "$tmp" || return 1
  mv -f "$tmp" "$dest" || return 1
}

replace_migrations() {
  local src="$1" dest="$2"
  local sql
  install -d -m 0755 "$dest" || return 1
  rm -f "$dest/"*.sql || return 1
  shopt -s nullglob
  for sql in "$src/"*.sql; do
    install -m 0644 "$sql" "$dest/$(basename "$sql")" || return 1
  done
  shopt -u nullglob
}

copy_release() {
  local src="$1" dest="$2"
  local name
  install -d -m 0755 "$dest" || return 1
  for name in "${PROGRAMS[@]}"; do
    [[ -f "$src/$name" ]] || return 1
    install_rename "$src/$name" "$dest/$name" 0755 || return 1
  done
  for name in "${WRAPPERS[@]}"; do
    if [[ -f "$src/$name" ]]; then
      install_rename "$src/$name" "$dest/$name" 0755 || return 1
    fi
  done
  if [[ -f "$src/release" ]]; then
    install_rename "$src/release" "$dest/release" 0644 || return 1
  fi
  if [[ -f "$src/SHA256SUMS" ]]; then
    install_rename "$src/SHA256SUMS" "$dest/SHA256SUMS" 0644 || return 1
  fi
  replace_migrations "$src/migrations" "$dest/migrations" || return 1
}

cleanup_new_files() {
  local dest="$1" name
  for name in "${PROGRAMS[@]}" "${WRAPPERS[@]}" release SHA256SUMS; do
    rm -rf "${dest}/${name}.new"
  done
}

same_file() {
  local src="$1" dest="$2"
  local src_type dest_type
  [[ -e "$src" || -L "$src" ]] || return 1
  [[ -e "$dest" || -L "$dest" ]] || return 1
  src_type="$(stat -c '%F' "$src")"
  dest_type="$(stat -c '%F' "$dest")"
  [[ "$src_type" == "$dest_type" ]] || return 1
  [[ "$(stat -c '%u %g %a %s %h' "$src")" == "$(stat -c '%u %g %a %s %h' "$dest")" ]] || return 1
  if [[ -L "$src" ]]; then
    [[ "$(readlink "$src")" == "$(readlink "$dest")" ]] || return 1
    return 0
  fi
  if [[ -f "$src" ]]; then
    cmp -s "$src" "$dest" || return 1
  fi
}

verify_tree() {
  local src="$1" dest="$2"
  local entry rel
  if [[ ! -e "$src" && ! -L "$src" ]]; then
    return 0
  fi
  if [[ ! -e "$dest" && ! -L "$dest" ]]; then
    echo "aside copy of $src is missing" >&2
    return 1
  fi
  if [[ -d "$src" && ! -L "$src" ]]; then
    [[ -d "$dest" && ! -L "$dest" ]] || { echo "aside copy of $src differs in type" >&2; return 1; }
    [[ "$(stat -c '%u %g %a' "$src")" == "$(stat -c '%u %g %a' "$dest")" ]] || { echo "aside copy of $src differs" >&2; return 1; }
    while IFS= read -r -d '' entry; do
      rel="${entry#"$src"/}"
      verify_tree "$entry" "$dest/$rel" || return 1
    done < <(find "$src" -mindepth 1 -maxdepth 1 -print0)
    while IFS= read -r -d '' entry; do
      rel="${entry#"$dest"/}"
      if [[ ! -e "$src/$rel" && ! -L "$src/$rel" ]]; then
        echo "aside copy of $src has extra $rel" >&2
        return 1
      fi
    done < <(find "$dest" -mindepth 1 -maxdepth 1 -print0)
    return 0
  fi
  same_file "$src" "$dest" || { echo "aside copy of $src differs" >&2; return 1; }
}

live_matches_previous() {
  local live="$1" prev="$2" name
  for name in "${PROGRAMS[@]}" "${WRAPPERS[@]}" release SHA256SUMS; do
    if [[ -e "$prev/$name" || -L "$prev/$name" ]]; then
      same_file "$prev/$name" "$live/$name" || return 1
    fi
  done
  local sql
  shopt -s nullglob
  for sql in "$prev/migrations/"*.sql; do
    same_file "$sql" "$live/migrations/$(basename "$sql")" || { shopt -u nullglob; return 1; }
  done
  for sql in "$live/migrations/"*.sql; do
    [[ -f "$prev/migrations/$(basename "$sql")" ]] || { shopt -u nullglob; return 1; }
  done
  shopt -u nullglob
  if [[ -e "$prev/aic" ]]; then
    same_file "$prev/aic" "$BINDIR/aic" || return 1
  fi
}

fill_if_empty() {
  local file="$1" key="$2" value="$3"
  if grep -q "^${key}=$" "$file"; then
    local tmp mode uid gid
    tmp="$(mktemp)"
    mode="$(stat -c '%a' "$file")"
    uid="$(stat -c '%u' "$file")"
    gid="$(stat -c '%g' "$file")"
    awk -v key="$key" -v value="$value" 'BEGIN{FS=OFS="="} $1==key && $2=="" {$2=value} {print}' "$file" >"$tmp"
    cat "$tmp" >"$file"
    chmod "$mode" "$file"
    chown "$uid:$gid" "$file" 2>/dev/null || true
    rm -f "$tmp"
  fi
}

wait_for_version() {
  local socket="$1" out state start_restarts restarts
  echo "waiting for aic version on $socket while aicd.service stays active" >&2
  start_restarts="$(systemctl show -p NRestarts --value aicd.service 2>/dev/null || echo 0)"
  while true; do
    state="$(systemctl is-active aicd.service 2>/dev/null || true)"
    if [[ "$state" == "failed" || "$state" == "inactive" ]]; then
      echo "aicd.service is $state" >&2
      return 1
    fi
    restarts="$(systemctl show -p NRestarts --value aicd.service 2>/dev/null || echo 0)"
    if [[ "$restarts" != "$start_restarts" ]]; then
      echo "aicd.service restarted" >&2
      return 1
    fi
    if out="$("$LIB/aic" --socket "$socket" version 2>/dev/null)"; then
      printf '%s' "$out"
      return 0
    fi
    sleep 0.1
  done
}

read_projid() {
  local dir="$1" projid
  projid="$(xfs_io -c stat "$dir" | awk '/fsxattr.projid/ { print $3 }')"
  [[ -n "$projid" ]] || aic_die "project id for $dir could not be read"
  printf '%s' "$projid"
}

# quota_row ID MOUNT prints: used KiB, hard KiB, used inodes, hard inodes.
quota_row() {
  local id="$1" mount="$2" kind report row out=""
  for kind in -b -i; do
    report="$(xfs_quota -x -c "report -p -N -n $kind" "$mount")" || aic_die "quota report for $mount failed"
    row="$(awk -v id="#$id" '$1 == id { print $2, $4; exit }' <<<"$report")"
    out+="${row:-0 0} "
  done
  printf '%s' "${out% }"
}
