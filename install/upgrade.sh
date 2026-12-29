#!/usr/bin/env bash
# Upgrades an installed host. Usage: upgrade.sh RELEASE_DIR
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$here/common.sh"

release="${1:-}"
[[ -n "$release" ]] || aic_die "usage: upgrade.sh RELEASE_DIR"
validate_release "$release"

aic_init_paths
load_env "$ETC/aicd.env"
require_keys EXPORT_ROOT SOCKET
refuse_running_containers
# A new release may require keys the previous file does not have. Add them
# empty, then refuse until the operator fills them. Nothing is replaced yet.
added=0
for key in "${AICD_REQUIRED_KEYS[@]}"; do
  if ! grep -q "^${key}=" "$ETC/aicd.env"; then
    printf '%s=\n' "$key" >>"$ETC/aicd.env"
    added=1
  fi
done
if [[ "$added" -eq 1 ]]; then
  load_env "$ETC/aicd.env"
fi
require_keys "${AICD_REQUIRED_KEYS[@]}"

backup_name="upgrade-$(date +%Y%m%d%H%M%S)"
export EXPORT_ROOT="$(env_get EXPORT_ROOT)"
"$LIB/aic" --socket "$(env_get SOCKET)" backup create "$backup_name" >/dev/null
export_dir="$(env_get EXPORT_ROOT)/$backup_name"
[[ -f "$export_dir/manifest.json" && -f "$export_dir/aic.db" ]] || aic_die "backup is not AVAILABLE"

install -d -m 0755 "$LIB/previous"
copy_release "$LIB" "$LIB/previous" || aic_die "could not save the previous release"
install -m 0755 "$LIB/common.sh" "$LIB/previous/common.sh"
install -m 0755 "$LIB/aic-fw-boot" "$LIB/previous/aic-fw-boot"
replace_migrations "$LIB/migrations" "$LIB/previous/migrations" || aic_die "could not save previous migrations"
if [[ -f "$LIB/release" ]]; then
  install -m 0644 "$LIB/release" "$LIB/previous/release"
fi
if [[ -f "$LIB/SHA256SUMS" ]]; then
  install -m 0644 "$LIB/SHA256SUMS" "$LIB/previous/SHA256SUMS"
fi
if [[ -f "$LIB/aicd-start" ]]; then
  install -m 0755 "$LIB/aicd-start" "$LIB/previous/aicd-start"
fi
if [[ -f "$LIB/aic-gateway-start" ]]; then
  install -m 0755 "$LIB/aic-gateway-start" "$LIB/previous/aic-gateway-start"
fi

stop_aic_services
refuse_running_containers

restore_previous() {
  cleanup_new_files "$LIB"
  bash -e -c '
    source "$1/common.sh"
    aic_init_paths
    copy_release "$LIB/previous" "$LIB" || exit 1
    install -m 0755 "$LIB/previous/common.sh" "$LIB/common.sh" || exit 1
    install -m 0755 "$LIB/previous/aic-fw-boot" "$LIB/aic-fw-boot" || exit 1
    replace_migrations "$LIB/previous/migrations" "$LIB/migrations" || exit 1
    install -d -m 0755 "$BINDIR" || exit 1
    install -m 0755 "$LIB/aic" "$BINDIR/aic" || exit 1
  ' bash "$here" || return 1
  live_matches_previous "$LIB" "$LIB/previous" || return 1
}

replace_status=0
bash -e -c '
  source "$1/common.sh"
  aic_init_paths
  copy_release "$2" "$LIB" || exit 1
  install -m 0755 "$1/common.sh" "$LIB/common.sh" || exit 1
  install -m 0755 "$1/aicd-start" "$LIB/aicd-start" || exit 1
  install -m 0755 "$1/aic-gateway-start" "$LIB/aic-gateway-start" || exit 1
  install -m 0755 "$1/aic-fw-boot" "$LIB/aic-fw-boot" || exit 1
  install -d -m 0755 "$BINDIR" || exit 1
  install -m 0755 "$LIB/aic" "$BINDIR/aic" || exit 1
' bash "$here" "$release" || replace_status=$?

if [[ "$replace_status" -ne 0 ]]; then
  if restore_previous; then
    aic_die "replace failed; previous files were restored"
  fi
  aic_die "replace failed; previous files were not fully restored"
fi

systemctl start aicd.service
systemctl start aic-gateway.service

if ! version_out="$(wait_for_version "$(env_get SOCKET)")"; then
  systemctl stop aicd.service || true
  aic_die "aicd did not answer; use rollback"
fi
client="$(awk '/^client / { print $2 }' <<<"$version_out")"
daemon="$(awk '/^daemon / { print $2 }' <<<"$version_out")"
[[ -n "$client" && "$client" == "$daemon" ]] || {
  systemctl stop aicd.service || true
  aic_die "version output: ${version_out}; use rollback"
}
release_version="$(awk -F= '/^version=/{print $2}' "$LIB/release")"
[[ -n "$release_version" && "$daemon" == "$release_version" ]] || {
  systemctl stop aicd.service || true
  aic_die "release file does not name the daemon version; use rollback"
}
echo "upgrade complete"
