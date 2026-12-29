#!/usr/bin/env bash
# Restores a backup onto a cleaned installation.
# Usage: rollback.sh EXPORT_DIR ASIDE_DIR
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$here/common.sh"

export_dir="${1:-}"
aside_dir="${2:-}"
[[ -n "$export_dir" && -n "$aside_dir" ]] || aic_die "usage: rollback.sh EXPORT_DIR ASIDE_DIR"
[[ -d "$export_dir" ]] || aic_die "export directory $export_dir is missing"
[[ ! -e "$aside_dir" ]] || aic_die "aside directory $aside_dir already exists"

aic_init_paths
load_env "$ETC/aicd.env"
require_keys DB STORAGE_ROOT CA_DIR SOCKET REMAP_USER PROJECT_UID_BASE PROJECT_GID_BASE PROJECT_ID_COUNT

removed=0
print_undo() {
  if [[ "$removed" -eq 1 ]]; then
    echo "put it back with: bash $here/rollback-undo.sh $aside_dir" >&2
  fi
}
trap print_undo EXIT

for tool in docker xfs_io xfs_quota cp df du stat findmnt; do
  command -v "$tool" >/dev/null || aic_die "$tool is required before rollback"
done

prev="$LIB/previous"
require_previous "$prev"

[[ -x "$LIB/aicd" ]] || aic_die "installed aicd is missing"
"$LIB/aicd" verify-backup --from "$export_dir" || aic_die "export failed backup verify"

storage_root="$(env_get STORAGE_ROOT)"
parent="$(dirname "$aside_dir")"
[[ -d "$parent" ]] || aic_die "aside parent $parent is missing"
[[ -e "$storage_root" ]] || aic_die "storage root $storage_root is missing"
storage_dev="$(device_of "$storage_root")"
aside_dev="$(device_of "$parent")"
[[ "$storage_dev" != "$aside_dev" ]] || aic_die "aside directory is on the same filesystem as the storage root"

need=0
for path in "$(env_get DB)" "$(env_get DB)-wal" "$(env_get DB)-shm" "$storage_root" "$(env_get CA_DIR)"; do
  if [[ -e "$path" ]]; then
    size="$(du -sb "$path" | awk '{print $1}')"
    need=$((need + size))
  fi
done
free="$(df -PB1 "$parent" | awk 'NR==2 {print $4}')"
[[ -n "$free" && "$free" -gt "$need" ]] || aic_die "aside directory does not have enough free space"

storage_mount="$(mount_of "$storage_root")"
[[ -n "$storage_mount" ]] || aic_die "mount point of $storage_root could not be read"
[[ "$(realpath "$storage_mount")" != "$(realpath "$storage_root")" ]] || aic_die "storage root is a mount point and cannot be replaced"
for path in "$storage_root" "$(env_get CA_DIR)"; do
  case "$(realpath "$export_dir")/" in
    "$(realpath -m "$path")"/*) aic_die "export is inside $path, which rollback removes" ;;
  esac
done

stop_aic_services
refuse_running_containers

install -d -m 0700 "$aside_dir"

: >"$aside_dir/quotas"
record_dir() {
  local dir="$1" rel="$2" projid row bhard ihard
  [[ -d "$dir" ]] || return 0
  projid="$(read_projid "$dir")"
  if [[ "$projid" == 0 ]]; then
    return 0
  fi
  row="$(quota_row "$projid" "$storage_mount")"
  read -r _ bhard _ ihard <<<"$row"
  printf '%s %s %s %s\n' "$rel" "$projid" "$bhard" "$ihard" >>"$aside_dir/quotas"
}

if [[ -d "$storage_root/resources" ]]; then
  for dir in "$storage_root/resources/"*; do
    [[ -d "$dir" ]] || continue
    record_dir "$dir" "resources/$(basename "$dir")"
  done
fi
if [[ -d "$storage_root/staging" ]]; then
  for dir in "$storage_root/staging/"*; do
    [[ -d "$dir" ]] || continue
    record_dir "$dir" "staging/$(basename "$dir")"
  done
fi

copy_one() {
  local src="$1" dest="$2"
  if [[ -e "$src" || -L "$src" ]]; then
    cp -a "$src" "$dest" || aic_die "aside copy of $src failed"
  fi
}
copy_one "$(env_get DB)" "$aside_dir/aic.db"
copy_one "$(env_get DB)-wal" "$aside_dir/aic.db-wal"
copy_one "$(env_get DB)-shm" "$aside_dir/aic.db-shm"
copy_one "$storage_root" "$aside_dir/storage"
copy_one "$(env_get CA_DIR)" "$aside_dir/ca"

verify_tree "$(env_get DB)" "$aside_dir/aic.db" || aic_die "aside copy of the database differs; originals were left in place"
verify_tree "$(env_get DB)-wal" "$aside_dir/aic.db-wal" || aic_die "aside copy of the database wal differs; originals were left in place"
verify_tree "$(env_get DB)-shm" "$aside_dir/aic.db-shm" || aic_die "aside copy of the database shm differs; originals were left in place"
verify_tree "$storage_root" "$aside_dir/storage" || aic_die "aside copy of storage differs; originals were left in place"
verify_tree "$(env_get CA_DIR)" "$aside_dir/ca" || aic_die "aside copy of the certificate authority differs; originals were left in place"

cleanup_new_files "$LIB"
copy_release "$LIB" "$aside_dir/release" || aic_die "could not save the current programs; originals were left in place"
# rollback-undo.sh deletes live state only when this file is present.
touch "$aside_dir/complete"
sync

removed=1
rm -f "$(env_get DB)" "$(env_get DB)-wal" "$(env_get DB)-shm"
rm -rf "$storage_root" "$(env_get CA_DIR)"

while read -r rel projid bhard ihard; do
  [[ -n "${projid:-}" ]] || continue
  [[ "$projid" == 0 ]] && continue
  xfs_quota -x -c "limit -p bhard=0 ihard=0 $projid" "$storage_mount" || aic_die "could not clear project id $projid"
  row="$(quota_row "$projid" "$storage_mount")"
  [[ "$row" == "0 0 0 0" ]] || aic_die "project id $projid still has usage or limits on $storage_mount"
done <"$aside_dir/quotas"

[[ ! -e "$(env_get DB)" ]] || aic_die "target is not clean: database path is present"
if [[ -d "$storage_root/resources" ]] && [[ -n "$(ls -A "$storage_root/resources" 2>/dev/null || true)" ]]; then
  aic_die "target is not clean: storage root already has resources"
fi
[[ ! -e "$(env_get CA_DIR)/ca.crt" ]] || aic_die "target is not clean: certificate authority already exists"

install -d -m 0700 "$storage_root" "$(env_get CA_DIR)"

if ! "$prev/aicd" restore \
  --from "$export_dir" \
  --db "$(env_get DB)" \
  --migrations "$prev/migrations" \
  --storage-root "$storage_root" \
  --ca-dir "$(env_get CA_DIR)" \
  --socket "$(env_get SOCKET)" \
  --remap-user "$(env_get REMAP_USER)" \
  --project-uid-base "$(env_get PROJECT_UID_BASE)" \
  --project-gid-base "$(env_get PROJECT_GID_BASE)" \
  --project-id-count "$(env_get PROJECT_ID_COUNT)"; then
  echo "restore failed; previous state is in $aside_dir" >&2
  exit 1
fi

copy_release "$prev" "$LIB" || aic_die "could not install the previous release"
install -m 0755 "$prev/common.sh" "$LIB/common.sh"
install -d -m 0755 "$BINDIR"
install -m 0755 "$LIB/aic" "$BINDIR/aic"

ids="$(docker_ps -aq --filter label=aic.environment_id)"
if [[ -n "$ids" ]]; then
  docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f
fi

systemctl start aicd.service
systemctl start aic-gateway.service
wait_for_version "$(env_get SOCKET)" >/dev/null || aic_die "aicd did not answer after the restore"
removed=0
trap - EXIT
echo "rollback complete"
