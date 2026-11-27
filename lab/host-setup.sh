#!/usr/bin/env bash
# One-time build-machine setup for M0.
# Toolchain installs run as the current user. libvirt needs sudo and a re-login.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$root/lab/versions.env"

rustup target add x86_64-unknown-linux-musl

gobin="${GOBIN:-$HOME/.local/bin}"
mkdir -p "$gobin"
GOBIN="$gobin" go install "github.com/bufbuild/buf/cmd/buf@${BUF_VERSION}"
GOBIN="$gobin" go install "google.golang.org/protobuf/cmd/protoc-gen-go@${PROTOC_GEN_GO_VERSION}"
GOBIN="$gobin" go install "google.golang.org/grpc/cmd/protoc-gen-go-grpc@${PROTOC_GEN_GO_GRPC_VERSION}"

echo "installed buf, protoc-gen-go, and protoc-gen-go-grpc into $gobin"
echo "installed rust target x86_64-unknown-linux-musl"

if ! command -v virsh >/dev/null 2>&1 || ! dpkg -s libvirt-dev >/dev/null 2>&1; then
  cat <<'EOF'

libvirt is not ready. Run these, then log out and back in so the group applies:

  sudo apt install qemu-kvm libvirt-daemon-system libvirt-dev gcc make pkg-config
  sudo usermod -aG libvirt "$USER"

Then install the Vagrant provider:

  vagrant plugin install vagrant-libvirt

EOF
  exit 1
fi

vagrant plugin list | grep -q vagrant-libvirt || vagrant plugin install vagrant-libvirt
echo "vagrant-libvirt is installed"
