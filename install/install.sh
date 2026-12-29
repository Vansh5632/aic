#!/usr/bin/env bash
# Installs AIC programs, units, and empty configuration. Does not enable aicd.
# Usage: install.sh RELEASE_DIR
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$here/common.sh"

release="${1:-}"
[[ -n "$release" ]] || aic_die "usage: install.sh RELEASE_DIR"
validate_release "$release"

aic_init_paths
if [[ -x "$LIB/aicd" ]]; then
  aic_die "aicd is already installed; use upgrade.sh"
fi
bash "$here/check-host.sh"

if [[ -z "${AIC_ROOT:-}" ]]; then
  if ! getent group aic-gateway >/dev/null; then
    groupadd --system aic-gateway
  fi
  if ! id aic-gateway >/dev/null 2>&1; then
    useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
  fi
  gpasswd -d aic-gateway docker >/dev/null 2>&1 || true
fi

install -d -m 0755 "$LIB" "$BINDIR" "$UNITDIR" "$UNITDIR/aicd.service.d" "$VAR"
if [[ -n "${AIC_ROOT:-}" ]]; then
  install -d -m 0750 "$RUNDIR"
  install -d -m 0750 "$ETC"
else
  install -d -m 0750 -o root -g aic-gateway "$RUNDIR"
  install -d -m 0750 -o root -g aic-gateway "$ETC"
fi
install -d -m 0751 "$PLATFORM"
install -d -m 0700 "$PLATFORM/storage" "$PLATFORM/import" "$PLATFORM/ca" "$FWDIR"

copy_release "$release" "$LIB"
install -m 0755 "$here/common.sh" "$LIB/common.sh"
install -m 0755 "$here/aicd-start" "$LIB/aicd-start"
install -m 0755 "$here/aic-gateway-start" "$LIB/aic-gateway-start"
install -m 0755 "$here/aic-fw-boot" "$LIB/aic-fw-boot"
install -m 0755 "$LIB/aic" "$BINDIR/aic"

install -m 0644 "$here/systemd/aicd.service" "$UNITDIR/aicd.service"
install -m 0644 "$here/systemd/aic-gateway.service" "$UNITDIR/aic-gateway.service"
install -m 0644 "$here/systemd/aic-fw.service" "$UNITDIR/aic-fw.service"
install -m 0644 "$here/systemd/aicd.service.d/10-platform-slice.conf" "$UNITDIR/aicd.service.d/10-platform-slice.conf"

write_config() {
  local src="$1" dest="$2" mode="$3"
  if [[ -f "$dest" ]]; then
    echo "kept existing $dest"
    return 0
  fi
  install -m "$mode" "$src" "$dest"
  if [[ -z "${AIC_ROOT:-}" && "$dest" == *gateway.env ]]; then
    chgrp aic-gateway "$dest"
  fi
}

write_config "$here/aicd.env" "$ETC/aicd.env" 0600
write_config "$here/gateway.env" "$ETC/gateway.env" 0640

prefix=""
if [[ -n "${AIC_ROOT:-}" ]]; then
  prefix="$AIC_ROOT"
fi
fill_if_empty "$ETC/aicd.env" SOCKET "${prefix}/run/aic/aicd.sock"
fill_if_empty "$ETC/aicd.env" DB "${prefix}/var/lib/aic/platform/aic.db"
fill_if_empty "$ETC/aicd.env" MIGRATIONS "${prefix}/usr/lib/aic/migrations"
fill_if_empty "$ETC/aicd.env" LAUNCHER "${prefix}/usr/lib/aic/aic-launcher"
fill_if_empty "$ETC/aicd.env" SIDECAR "${prefix}/usr/lib/aic/aic-sidecar"
fill_if_empty "$ETC/aicd.env" CA_DIR "${prefix}/var/lib/aic/platform/ca"
fill_if_empty "$ETC/aicd.env" STORAGE_ROOT "${prefix}/var/lib/aic/platform/storage"
fill_if_empty "$ETC/aicd.env" IMPORT_ROOT "${prefix}/var/lib/aic/platform/import"
fill_if_empty "$ETC/aicd.env" FIREWALL_HELPER "${prefix}/usr/lib/aic/aic-fw"
fill_if_empty "$ETC/aicd.env" FIREWALL_DIR "${prefix}/var/lib/aic/fw"
fill_if_empty "$ETC/aicd.env" GATEWAY_SOCKET "${prefix}/run/aic/gateway.sock"
fill_if_empty "$ETC/aicd.env" GATEWAY_UID "$(id -u aic-gateway)"
fill_if_empty "$ETC/aicd.env" GATEWAY_GID "$(id -g aic-gateway)"
fill_if_empty "$ETC/gateway.env" CONTROL_SOCKET "${prefix}/run/aic/gateway.sock"

systemctl daemon-reload || true
echo "install complete; configuration still needs operator values"
