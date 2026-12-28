# shellcheck shell=bash
# Shared lab configuration for the qualification suites. Source this file.
# It sets LAB_ARGS, the aicd flags every suite passes, so that all results come
# from one configuration. pool-args.sh, m6-pools.env, m7-network.env, and aic-fw
# sit next to this file.
lab_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ "$(hostname)" != "aic-lab" ]]; then
  echo "FAIL this suite changes firewall rules and runs only on the lab VM"
  exit 1
fi
if [[ "$(id -u)" != 0 ]]; then
  echo "FAIL this suite must run as root"
  exit 1
fi

# Storage roots belong on the XFS filesystem with project quotas.
export TMPDIR="${LAB_TMPDIR:-/var/lib/aic/qualification}"
install -d -m 0755 "$TMPDIR"

export AIC_FIREWALL_HELPER="${AIC_FIREWALL_HELPER:-$lab_dir/aic-fw}"
# shellcheck disable=SC1091
source "$lab_dir/pool-args.sh"

lab_remap=none
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  lab_remap=dockremap
fi

lab_run="$(mktemp -d)"
chmod 0755 "$lab_run"
LAB_ARGS=(
  --remap-user "$lab_remap"
  --project-uid-base 1 --project-gid-base 1 --project-id-count 65534
  "${AIC_POOL_ARGS[@]}"
  --gateway-socket "$lab_run/gateway.sock"
)

# FR-43 refuses a loopback or private clone host. This documentation-range
# address lives only on the VM's lo and stands in for a public git server.
lab_git_host=203.0.113.10
ip addr replace "$lab_git_host/32" dev lo

# lab_aicd_running reports a live daemon. Quota limits on this disk belong to
# that process while it is running, including the reboot suite's service.
lab_aicd_running() {
  pgrep -x aicd >/dev/null 2>&1 && return 0
  systemctl is-active --quiet aicd.service 2>/dev/null && return 0
  return 1
}

# lab_scratch_quota_context is the dedicated lab XFS disk with project quotas,
# and only when no daemon and no default installation can still own a limit.
lab_scratch_quota_context() {
  local opts
  if lab_aicd_running; then
    echo "FAIL scratch quota clear refused: aicd is still running"
    return 1
  fi
  if [[ -e /var/lib/aic/aic.db ]]; then
    echo "FAIL scratch quota clear refused: /var/lib/aic/aic.db is present"
    return 1
  fi
  if ! mountpoint -q /var/lib/aic; then
    echo "FAIL scratch quota clear refused: /var/lib/aic is not a mount point"
    return 1
  fi
  if [[ "$(findmnt -n -o FSTYPE /var/lib/aic 2>/dev/null || true)" != xfs ]]; then
    echo "FAIL scratch quota clear refused: /var/lib/aic is not XFS"
    return 1
  fi
  opts="$(findmnt -n -o OPTIONS /var/lib/aic 2>/dev/null || true)"
  case "$opts" in
    *prjquota*|*pquota*) ;;
    *)
      echo "FAIL scratch quota clear refused: /var/lib/aic is missing project quotas"
      return 1
      ;;
  esac
  if ! command -v xfs_quota >/dev/null || ! command -v python3 >/dev/null; then
    echo "FAIL scratch quota clear refused: xfs_quota or python3 is missing"
    return 1
  fi
  return 0
}

# lab_scratch_projids prints XFS project ids recorded by leftover scratch
# databases. The default installation database is skipped.
lab_scratch_projids() {
  local db
  find /var/lib/aic -xdev -type f -name aic.db 2>/dev/null | sort | while IFS= read -r db; do
    [[ "$db" == /var/lib/aic/aic.db ]] && continue
    python3 - "$db" <<'PY'
import sqlite3, sys
path = sys.argv[1]
try:
    con = sqlite3.connect("file:%s?mode=ro" % path, uri=True, timeout=5)
except sqlite3.Error:
    raise SystemExit(0)
ids = set()
for table in ("storage_resources", "storage_quota_reservations"):
    try:
        rows = con.execute(
            "select xfs_projid from %s where xfs_projid is not null" % table
        )
    except sqlite3.Error:
        continue
    for (val,) in rows:
        try:
            n = int(val)
        except (TypeError, ValueError):
            continue
        if n > 0:
            ids.add(n)
for n in sorted(ids):
    print(n)
PY
  done
}

# lab_xfs_limited_projects prints "id used_blocks hard_blocks used_inodes hard_inodes"
# for every project id above 0 that currently has a hard limit.
lab_xfs_limited_projects() {
  local blocks inodes
  blocks="$(xfs_quota -x -c 'report -p -N -n -b' /var/lib/aic)" || return 1
  inodes="$(xfs_quota -x -c 'report -p -N -n -i' /var/lib/aic)" || return 1
  awk '
    FNR == NR {
      if ($1 ~ /^#[1-9][0-9]*$/) {
        id = $1
        sub(/^#/, "", id)
        bused[id] = $2 + 0
        bhard[id] = $4 + 0
      }
      next
    }
    {
      if ($1 ~ /^#[1-9][0-9]*$/) {
        id = $1
        sub(/^#/, "", id)
        iused[id] = $2 + 0
        ihard[id] = $4 + 0
      }
    }
    END {
      for (id in bhard) ids[id] = 1
      for (id in ihard) ids[id] = 1
      for (id in ids) {
        bh = bhard[id] + 0
        ih = ihard[id] + 0
        if (bh > 0 || ih > 0) {
          print id, bused[id] + 0, bh, iused[id] + 0, ih
        }
      }
    }
  ' <(printf '%s\n' "$blocks") <(printf '%s\n' "$inodes")
}

lab_clear_project_limit() {
  local id="$1"
  [[ "$id" =~ ^[1-9][0-9]*$ ]] || return 1
  xfs_quota -x -c "limit -p bsoft=0 bhard=0 isoft=0 ihard=0 $id" /var/lib/aic
}

# lab_clear_scratch_quotas removes leftover test limits from the lab XFS disk.
# A new scratch database reuses project ids from 1. Staging now inherits that
# id before publish, so a leftover hard limit fails the next import with
# ENOSPC while the disk still has free space. Limits are cleared only for ids
# named by a leftover scratch database, or for a limited id with no remaining
# usage after those scratch files are gone. Project 0 and a quota that still
# has usage and is absent from every scratch database are left in place.
lab_clear_scratch_quotas() {
  local id used_b hard_b used_i hard_i report
  local -A scratch=()
  lab_scratch_quota_context || return 1
  while IFS= read -r id; do
    [[ "$id" =~ ^[1-9][0-9]*$ ]] || continue
    scratch["$id"]=1
  done < <(lab_scratch_projids)
  rm -rf "$TMPDIR"/tmp.*
  report="$(lab_xfs_limited_projects)" || {
    echo "FAIL scratch quota clear could not read project quotas"
    return 1
  }
  while read -r id used_b hard_b used_i hard_i; do
    [[ "$id" =~ ^[1-9][0-9]*$ ]] || continue
    if [[ -n "${scratch[$id]:-}" ]]; then
      lab_clear_project_limit "$id" || return 1
      continue
    fi
    if [[ "$used_b" == 0 && "$used_i" == 0 ]]; then
      lab_clear_project_limit "$id" || return 1
    fi
  done <<<"$report"
  # A scratch id whose dquot is already gone needs no clear. Recheck that
  # every scratch id named above no longer has a hard limit.
  report="$(lab_xfs_limited_projects)" || {
    echo "FAIL scratch quota clear could not re-read project quotas"
    return 1
  }
  while read -r id used_b hard_b used_i hard_i; do
    [[ "$id" =~ ^[1-9][0-9]*$ ]] || continue
    [[ -n "${scratch[$id]:-}" ]] || continue
    echo "FAIL scratch project quota $id is still limited"
    return 1
  done <<<"$report"
  return 0
}

# lab_clear_scratch deletes the scratch files of earlier suites. A new database
# hands out XFS project ids from the start again, so old files would be charged
# to the new resources. Call it before a suite, so a failed run can be inspected.
# Project-quota limits survive that deletion, so the same call also clears the
# leftover test limits after the lab-context checks above.
lab_clear_scratch() {
  lab_clear_scratch_quotas
}

# lab_ensure_probe_cgroup creates the empty lab probe cgroup. nftables refuses
# a socket cgroupv2 match whose path is absent, even when aicd itself is not
# in that cgroup.
lab_ensure_probe_cgroup() {
  if [[ -n "${PROBE_LEVEL:-}" && "${PROBE_LEVEL}" != 0 && -n "${PROBE_CGROUP:-}" ]]; then
    mkdir -p "/sys/fs/cgroup${PROBE_CGROUP}"
  fi
}

# lab_reset removes what an earlier suite left on this VM. It touches only
# platform-labelled containers, managed bridges, and platform-owned tables.
lab_reset() {
  lab_ensure_probe_cgroup
  systemctl disable --now aicd.service aic-gateway.service >/dev/null 2>&1 || true
  pkill -9 -x aicd 2>/dev/null || true
  pkill -9 -x aic-gateway 2>/dev/null || true
  docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker ps -aq --filter label=aic.spike | xargs -r docker rm -f >/dev/null 2>&1 || true
  local id
  for id in $(docker network ls -q); do
    if docker network inspect "$id" --format '{{index .Options "com.docker.network.bridge.name"}}' 2>/dev/null | grep -q "^${FW_BRIDGE_PREFIX}"; then
      docker network rm "$id" >/dev/null 2>&1 || true
    fi
  done
  nft delete table inet "$FW_INET_TABLE" 2>/dev/null || true
  nft delete table bridge "$FW_BRIDGE_TABLE" 2>/dev/null || true
  nft delete table inet "$FW_QUARANTINE_INET_TABLE" 2>/dev/null || true
  nft delete table bridge "$FW_QUARANTINE_BRIDGE_TABLE" 2>/dev/null || true
}
