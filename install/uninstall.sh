#!/usr/bin/env bash
# Removes programs and the aicd and gateway units. Leaves state, configuration, and the boot guard.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$here/common.sh"
aic_init_paths

stop_aic_services
systemctl disable aic-gateway.service || true
systemctl disable aicd.service || true

rm -f "$UNITDIR/aicd.service" "$UNITDIR/aic-gateway.service"
rm -f "$UNITDIR/aicd.service.d/10-platform-slice.conf"
rm -f "$BINDIR/aic"
rm -f "$LIB/aicd" "$LIB/aic" "$LIB/aic-sidecar" "$LIB/aic-gateway" "$LIB/aic-launcher"
rm -f "$LIB/aicd-start" "$LIB/aic-gateway-start" "$LIB/release"
rm -rf "$LIB/migrations" "$LIB/previous"

# aic-fw, aic-fw-boot, common.sh, /etc/aic, boot.nft, and /var/lib/aic stay.
[[ -x "$LIB/aic-fw-boot" ]] || aic_die "aic-fw-boot is missing after uninstall"
[[ -f "$LIB/common.sh" ]] || aic_die "common.sh is missing after uninstall"
[[ -f "$ETC/aicd.env" ]] || aic_die "aicd.env is missing after uninstall"
systemctl daemon-reload || true
echo "uninstall complete"
