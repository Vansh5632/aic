#!/usr/bin/env bash
# Puts aside state back after a failed rollback.
# Usage: rollback-undo.sh ASIDE_DIR
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$here/common.sh"

aside_dir="${1:-}"
[[ -n "$aside_dir" ]] || aic_die "usage: rollback-undo.sh ASIDE_DIR"
[[ -f "$aside_dir/complete" ]] || aic_die "$aside_dir is not a complete aside copy; nothing was changed"

aic_init_paths
load_env "$ETC/aicd.env"
require_keys DB STORAGE_ROOT CA_DIR

storage_root="$(env_get STORAGE_ROOT)"
# The storage root itself may be gone. Its parent is on the same filesystem.
storage_mount="$(mount_of "$(dirname "$storage_root")")"
[[ -n "$storage_mount" ]] || aic_die "mount point of $storage_root could not be read"

stop_aic_services
refuse_running_containers

rm -f "$(env_get DB)" "$(env_get DB)-wal" "$(env_get DB)-shm" "$(env_get DB).restoring"
rm -rf "$storage_root" "$(env_get CA_DIR)"

copy_one() {
  local src="$1" dest="$2"
  if [[ -e "$src" || -L "$src" ]]; then
    cp -a "$src" "$dest" || aic_die "could not copy $src back"
  fi
}

# Entries inherit the project id only when the directory has it before the copy.
while read -r rel projid _; do
  dir="$storage_root/$rel"
  mkdir -p "$dir"
  xfs_quota -x -c "project -s -p $dir $projid" "$storage_mount" >/dev/null || aic_die "could not set project id $projid on $dir"
  got="$(read_projid "$dir")"
  [[ "$got" == "$projid" ]] || aic_die "project id of $dir is $got, want $projid"
done <"$aside_dir/quotas"

copy_one "$aside_dir/aic.db" "$(env_get DB)"
copy_one "$aside_dir/aic.db-wal" "$(env_get DB)-wal"
copy_one "$aside_dir/aic.db-shm" "$(env_get DB)-shm"
cp -aT "$aside_dir/storage" "$storage_root" || aic_die "could not copy storage back"
copy_one "$aside_dir/ca" "$(env_get CA_DIR)"

verify_tree "$aside_dir/aic.db" "$(env_get DB)" || aic_die "restored database differs from the aside copy"
verify_tree "$aside_dir/aic.db-wal" "$(env_get DB)-wal" || aic_die "restored database wal differs from the aside copy"
verify_tree "$aside_dir/aic.db-shm" "$(env_get DB)-shm" || aic_die "restored database shm differs from the aside copy"
verify_tree "$aside_dir/storage" "$storage_root" || aic_die "restored storage differs from the aside copy"
verify_tree "$aside_dir/ca" "$(env_get CA_DIR)" || aic_die "restored certificate authority differs from the aside copy"

# xfs_quota reports KiB and takes bytes. It can exit 0 after a failure.
while read -r rel projid bhard ihard; do
  xfs_quota -x -c "limit -p bhard=${bhard}k ihard=$ihard $projid" "$storage_mount" || aic_die "could not restore limits for project id $projid"
  row="$(quota_row "$projid" "$storage_mount")"
  read -r _ got_bhard _ got_ihard <<<"$row"
  [[ "$got_bhard $got_ihard" == "$bhard $ihard" ]] || aic_die "limits of project id $projid are $got_bhard $got_ihard, want $bhard $ihard"
done <"$aside_dir/quotas"

copy_release "$aside_dir/release" "$LIB" || aic_die "could not put the programs back"
install -m 0755 "$LIB/aic" "$BINDIR/aic"

echo "undo complete"
