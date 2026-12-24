#!/usr/bin/env bash
# Idempotent lab host setup. Safe to run more than once.
set -euo pipefail

versions=/vagrant/lab/versions.env
if [[ ! -f "$versions" ]]; then
  echo "missing $versions; the lab directory was not synced into the guest" >&2
  exit 1
fi
# shellcheck disable=SC1090
source "$versions"

if [[ ! -e /sys/fs/cgroup/cgroup.controllers ]]; then
  echo "cgroup v2 is required: /sys/fs/cgroup/cgroup.controllers is missing" >&2
  exit 1
fi

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y ca-certificates curl xfsprogs nftables iptables conntrack

install -m 0755 -d /etc/apt/keyrings
if [[ ! -f /etc/apt/keyrings/docker.asc ]]; then
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
fi

# shellcheck disable=SC1091
source /etc/os-release
arch="$(dpkg --print-architecture)"
echo "deb [arch=${arch} signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu ${VERSION_CODENAME} stable" \
  > /etc/apt/sources.list.d/docker.list
apt-get update
apt-get install -y --allow-downgrades \
  "docker-ce=${DOCKER_CE_VERSION}" \
  "docker-ce-cli=${DOCKER_CE_CLI_VERSION}" \
  "containerd.io=${CONTAINERD_VERSION}"
apt-mark hold docker-ce docker-ce-cli containerd.io

for cmd in iptables ip6tables; do
  target="/usr/sbin/${cmd}-nft"
  if [[ ! -x "$target" ]]; then
    echo "missing $target" >&2
    exit 1
  fi
  update-alternatives --set "$cmd" "$target"
done

install -d -m 0755 /etc/docker
daemon=/etc/docker/daemon.json
tmp="$(mktemp)"
cat > "$tmp" <<'EOF'
{
  "exec-opts": ["native.cgroupdriver=systemd"],
  "userns-remap": "default"
}
EOF
if ! cmp -s "$tmp" "$daemon"; then
  install -m 0644 "$tmp" "$daemon"
  need_restart=1
else
  need_restart=0
fi
rm -f "$tmp"
systemctl enable docker
if [[ "$need_restart" == 1 ]] || ! systemctl is-active --quiet docker; then
  systemctl restart docker
fi

if id vagrant >/dev/null 2>&1; then
  usermod -aG docker vagrant
fi

disk=/dev/vdb
for _ in $(seq 1 20); do
  [[ -b "$disk" ]] && break
  sleep 1
done
if [[ ! -b "$disk" ]]; then
  echo "expected the extra virtio disk at $disk" >&2
  lsblk >&2 || true
  exit 1
fi

if ! blkid "$disk" >/dev/null 2>&1; then
  mkfs.xfs -f "$disk"
fi

install -d -m 0755 /var/lib/aic
uuid="$(blkid -s UUID -o value "$disk")"
fstab_line="UUID=${uuid} /var/lib/aic xfs prjquota,noatime 0 2"
if grep -q '[[:space:]]/var/lib/aic[[:space:]]' /etc/fstab; then
  if ! grep '[[:space:]]/var/lib/aic[[:space:]]' /etc/fstab | grep -q prjquota; then
    echo "/etc/fstab already mounts /var/lib/aic without prjquota" >&2
    exit 1
  fi
else
  printf '%s\n' "$fstab_line" >> /etc/fstab
fi

if mountpoint -q /var/lib/aic; then
  opts="$(findmnt -no OPTIONS /var/lib/aic)"
  case "$opts" in
    *prjquota*|*pquota*) ;;
    *) mount -o remount,prjquota /var/lib/aic ;;
  esac
else
  mount /var/lib/aic
fi

if ! getent group aic-gateway >/dev/null; then
  groupadd --system aic-gateway
fi
if ! id aic-gateway >/dev/null 2>&1; then
  useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
fi
# The gateway must not join docker, and it must not read durable control state.
gpasswd -d aic-gateway docker >/dev/null 2>&1 || true
install -d -m 0750 -o root -g aic-gateway /run/aic
install -d -m 0755 /etc/systemd/system /usr/lib/aic /var/lib/aic/fw /etc/systemd/system/docker.service.d
# shellcheck disable=SC1091
source /vagrant/lab/m7-network.env
for var in FW_BRIDGE_PREFIX FW_BOOT_INET_TABLE FW_BOOT_BRIDGE_TABLE FW_BOOT_PRIORITY FW_QUARANTINE_INET_TABLE FW_QUARANTINE_BRIDGE_TABLE FW_QUARANTINE_PRIORITY; do
  if [[ -z "${!var}" ]]; then
    echo "lab fixture is missing $var" >&2
    exit 1
  fi
done
if [[ ! -f /vagrant/lab/boot.nft ]]; then
  echo "lab/boot.nft is missing; render it with aic-fw boot from the fixture values" >&2
  exit 1
fi
install -m 0600 -o root -g root /vagrant/lab/boot.nft /var/lib/aic/fw/boot.nft
# Missing or invalid boot policy fails the unit. There is no ExecStop, so
# stopping the unit does not flush host rules. Docker re-checks the guard
# on its next start; this script does not restart Docker.
cat >/etc/systemd/system/aic-fw.service <<EOF
[Unit]
Description=AIC firewall boot guard
DefaultDependencies=no
Before=docker.service
After=local-fs.target
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c '/usr/sbin/nft -f /var/lib/aic/fw/boot.nft && nft list table inet ${FW_BOOT_INET_TABLE} | grep -q boot_fwd'
[Install]
WantedBy=multi-user.target
EOF
cat >/etc/systemd/system/docker.service.d/10-aic-fw.conf <<EOF
[Unit]
Requires=aic-fw.service
After=aic-fw.service
[Service]
ExecStartPre=/bin/sh -c '/usr/sbin/nft -f /var/lib/aic/fw/boot.nft && nft list table inet ${FW_BOOT_INET_TABLE} | grep -q boot_fwd'
EOF
install -d -m 0755 /etc/systemd/system/aicd.service.d
install -m 0644 /vagrant/lab/systemd/aicd.service.d/10-platform-slice.conf \
  /etc/systemd/system/aicd.service.d/10-platform-slice.conf
# Lab fixture timeouts. They are not compiled into aic-gateway.
cat >/etc/systemd/system/aic-gateway.service <<EOF
[Unit]
Description=AIC exposure gateway
After=network.target
[Service]
Type=simple
User=aic-gateway
Group=aic-gateway
Slice=platform-control.slice
ExecStart=/usr/lib/aic/aic-gateway --control-socket /run/aic/gateway.sock --connect-timeout 2s --idle-timeout 30s --buffer-bytes 32768
Restart=on-failure
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
InaccessiblePaths=/var/lib/aic
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable aic-fw.service

echo "lab provision complete"
