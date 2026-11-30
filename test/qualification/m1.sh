#!/usr/bin/env bash
# Build the M1 spike and run ADR-0006 gates on the lab VM.
# Writes docs/qualification/m1-<date>.md whether the gates pass or fail.
set -u

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"

make build
cargo build --release --target x86_64-unknown-linux-musl --manifest-path launcher/Cargo.toml --features failpoints
cp target/x86_64-unknown-linux-musl/release/aic-launcher bin/aic-launcher-failpoints
mkdir -p bin
CGO_ENABLED=0 go build -trimpath -o bin/aic-m1-driver ./test/qualification/m1/driver

cd lab
set +e
if vagrant ssh -c 'true' >/dev/null 2>&1; then
  vagrant rsync
  guest="$(vagrant ssh -c 'sudo bash /vagrant/test/qualification/m1-gates.sh' 2>&1)"
  guest_rc=$?
  inventory="$(vagrant ssh -c 'sudo /vagrant/lab/inventory.sh')"
else
  # This shell cannot open the system libvirt socket. The VM is already
  # running; sync and run over its vagrant SSH key.
  key="$root/lab/.vagrant/machines/default/libvirt/private_key"
  ip="$(python3 -c 'import json; print(json.load(open("/var/lib/libvirt/dnsmasq/virbr1.status"))[0]["ip-address"])')"
  export RSYNC_RSH="ssh -i ${key} -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o IdentitiesOnly=yes -o LogLevel=ERROR"
  ssh_cmd=(ssh -i "$key" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o IdentitiesOnly=yes -o LogLevel=ERROR "vagrant@${ip}")
  "${ssh_cmd[@]}" 'sudo mkdir -p /vagrant/test/qualification && sudo chown -R vagrant:vagrant /vagrant/test /vagrant/lab /vagrant/bin'
  rsync -a --delete --exclude '.vagrant/' "$root/lab/" "vagrant@${ip}:/vagrant/lab/"
  rsync -a --delete "$root/bin/" "vagrant@${ip}:/vagrant/bin/"
  rsync -a --delete "$root/test/qualification/" "vagrant@${ip}:/vagrant/test/qualification/"
  guest="$("${ssh_cmd[@]}" 'sudo bash /vagrant/test/qualification/m1-gates.sh' 2>&1)"
  guest_rc=$?
  inventory="$("${ssh_cmd[@]}" 'sudo /vagrant/lab/inventory.sh' 2>&1)"
fi
set -e
cd "$root"
printf '%s\n' "$guest"
commit="unknown"
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  commit="$(git rev-parse HEAD)"
fi
stamp="$(date -u +%Y-%m-%d)"
out="docs/qualification/m1-${stamp}.md"
mkdir -p docs/qualification
{
  echo "# M1 qualification ${stamp}"
  echo
  if printf '%s\n' "$guest" | grep -q '^FAIL '; then
    echo "Result: fail"
  elif [[ "$guest_rc" != "0" ]]; then
    echo "Result: fail"
  else
    echo "Result: pass"
  fi
  echo
  echo "- Commit: ${commit}"
  if ! git diff --quiet --ignore-submodules 2>/dev/null || ! git diff --cached --quiet --ignore-submodules 2>/dev/null; then
    echo "- Worktree: dirty relative to that commit. The guest ran the tree that was synced for this file, not an unmodified checkout."
  fi
  echo "- Go: $(go version)"
  echo "- Rust: $(rustc --version)"
  echo "- Docker client maximum API: 1.57 (github.com/moby/moby/client v0.6.3). The connection negotiates down to the daemon."
  echo "- live-restore: off, unless daemon.json below says otherwise. Gate 9 expects conservative reconciliation."
  echo
  echo "Guest:"
  echo
  echo '```'
  echo "${inventory}"
  echo '```'
  echo
  echo "Gate output:"
  echo
  echo '```'
  echo "${guest}"
  echo '```'
} > "$out"
echo "wrote ${out}"
if printf '%s\n' "$guest" | grep -q '^FAIL ' || [[ "$guest_rc" != "0" ]]; then
  exit 1
fi
