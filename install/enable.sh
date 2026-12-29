#!/usr/bin/env bash
# Renders the boot guard, installs the Docker drop-in, and starts the services.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$here/common.sh"
aic_init_paths
load_env "$ETC/aicd.env"
require_keys "${AICD_REQUIRED_KEYS[@]}"
load_env "$ETC/gateway.env"
require_keys "${GATEWAY_REQUIRED_KEYS[@]}"

load_env "$ETC/aicd.env"
connect="$(env_get EXPOSURE_CONNECT_TIMEOUT)"
idle="$(env_get EXPOSURE_IDLE_TIMEOUT)"
buffer="$(env_get EXPOSURE_BUFFER_BYTES)"
load_env "$ETC/gateway.env"
[[ "$(env_get CONNECT_TIMEOUT)" == "$connect" ]] || aic_die "CONNECT_TIMEOUT does not match EXPOSURE_CONNECT_TIMEOUT"
[[ "$(env_get IDLE_TIMEOUT)" == "$idle" ]] || aic_die "IDLE_TIMEOUT does not match EXPOSURE_IDLE_TIMEOUT"
[[ "$(env_get BUFFER_BYTES)" == "$buffer" ]] || aic_die "BUFFER_BYTES does not match EXPOSURE_BUFFER_BYTES"

load_env "$ETC/aicd.env"
"$LIB/aic-fw" boot \
  --out "$FWDIR/boot.nft" \
  --inet-table "$(env_get FW_BOOT_INET_TABLE)" \
  --bridge-table "$(env_get FW_BOOT_BRIDGE_TABLE)" \
  --priority "$(env_get FW_BOOT_PRIORITY)" \
  --prefix "$(env_get FW_BRIDGE_PREFIX)"
chmod 0600 "$FWDIR/boot.nft"
nft -f "$FWDIR/boot.nft"
# grep -q would stop reading early, and nft would then die of SIGPIPE.
nft list table inet "$(env_get FW_BOOT_INET_TABLE)" | grep boot_fwd >/dev/null

install -d -m 0755 "$UNITDIR/docker.service.d"
install -m 0644 "$here/systemd/docker.service.d/10-aic-fw.conf" "$UNITDIR/docker.service.d/10-aic-fw.conf"

systemctl daemon-reload
systemctl enable --now aic-fw.service
systemctl enable --now aicd.service
systemctl enable --now aic-gateway.service
wait_for_version "$(env_get SOCKET)" >/dev/null || aic_die "aicd did not answer; see journalctl -u aicd.service"
echo "enable complete"
