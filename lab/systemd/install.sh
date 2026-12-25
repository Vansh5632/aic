#!/usr/bin/env bash
# Installs the lab service files without enabling them. Usage: install.sh LAB_DIR
set -euo pipefail

lab="$1"
install -d -m 0755 /usr/lib/aic /etc/systemd/system/aicd.service.d
install -m 0755 "$lab/systemd/aicd-lab" /usr/lib/aic/aicd-lab
install -m 0644 "$lab/pool-args.sh" "$lab/m6-pools.env" "$lab/m7-network.env" /usr/lib/aic/
install -m 0644 "$lab/systemd/aicd.service" "$lab/systemd/aic-gateway.service" /etc/systemd/system/
install -m 0644 "$lab/systemd/aicd.service.d/10-platform-slice.conf" /etc/systemd/system/aicd.service.d/
systemctl daemon-reload
