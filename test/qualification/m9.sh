#!/usr/bin/env bash
# Compile the M9a binaries and run BR-01 to BR-06 and BR-08 to BR-10 on the lab VM.
# BR-07 destroys the VM and runs only when M9_DESTROY_VM=yes.
# A missing VM is recorded as not run. It is not a pass.
# A dirty worktree does not close M9a.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M9_LAB:-/home/vansh5632/aic/lab}"

stage="$(mktemp -d)"
host_bundle="$(mktemp -d)"
ssh_config="$(mktemp)"
guest_log="$(mktemp)"
prepare_log="$(mktemp)"
restore_log="$(mktemp)"
trap 'rm -rf "$stage" "$host_bundle" "$ssh_config" "$guest_log" "$prepare_log" "$restore_log"' EXIT

echo "m9: compile"
CGO_ENABLED=1 go build -o "$stage/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$stage/aic" ./cmd/aic
CGO_ENABLED=0 go build -o "$stage/aic-fw" ./cmd/aic-fw
CGO_ENABLED=0 go build -o "$stage/aic-sidecar" ./cmd/aic-sidecar
CGO_ENABLED=0 go build -o "$stage/aic-gateway" ./cmd/aic-gateway
CGO_ENABLED=0 go build -o "$stage/m4-claim" ./test/qualification/m4/claim
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$stage/aic-launcher"
cp test/qualification/m9/gates.sh test/qualification/m9/prepare-clean.sh test/qualification/m9/clean-install.sh "$stage/"
chmod +x "$stage/gates.sh" "$stage/prepare-clean.sh" "$stage/clean-install.sh"
cp -a migrations "$stage/migrations"
cp lab/pool-args.sh lab/m6-pools.env lab/m7-network.env lab/boot.nft "$stage/"

copy_stage() {
  tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c "rm -rf /tmp/aic-m9 && mkdir -p /tmp/aic-m9 && tar xzf - -C /tmp/aic-m9")
}

guest_status=1
br07_status=1
if [[ -d "$lab" ]] && (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m9: lab VM is running"
  set +e
  (cd "$lab" && vagrant ssh -c "sudo pkill -9 -f /tmp/aic-m9/aicd || true; sudo pkill -9 -f './gates.sh' || true")
  tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c "rm -rf /tmp/aic-m9 && mkdir -p /tmp/aic-m9 && tar xzf - -C /tmp/aic-m9 && cd /tmp/aic-m9 && sudo ./gates.sh") | tee "$guest_log"
  guest_status="${PIPESTATUS[1]}"
  set -e
else
  echo "m9: lab VM is not running; guest gates were not run" | tee "$guest_log"
fi

if [[ "${M9_DESTROY_VM:-}" == "yes" ]]; then
  if [[ "$guest_status" -ne 0 ]]; then
    echo "m9: BR-07 was not run because the in-VM gates failed" | tee "$restore_log"
  elif [[ ! -d "$lab" ]] || ! (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
    echo "m9: BR-07 was not run because the lab VM is not running" | tee "$restore_log"
  else
    echo "m9: BR-07 prepare export on the source VM"
    set +e
    copy_stage
    (cd "$lab" && vagrant ssh -c "cd /tmp/aic-m9 && sudo ./prepare-clean.sh") | tee "$prepare_log"
    prepare_status="${PIPESTATUS[0]}"
    set -e
    if [[ "$prepare_status" -ne 0 ]]; then
      echo "m9: BR-07 source export failed; the VM was not destroyed"
      br07_status=1
    else
      echo "m9: copy the export off the VM"
      (cd "$lab" && vagrant ssh-config) > "$ssh_config"
      (cd "$lab" && vagrant ssh -c "sudo rm -f /var/tmp/aic-br07-bundle.tgz && sudo tar -C /var/tmp -czf /var/tmp/aic-br07-bundle.tgz aic-br07-bundle && sudo chown vagrant:vagrant /var/tmp/aic-br07-bundle.tgz")
      scp -F "$ssh_config" default:/var/tmp/aic-br07-bundle.tgz "$host_bundle/aic-br07-bundle.tgz"
      tar -C "$host_bundle" -xzf "$host_bundle/aic-br07-bundle.tgz"
      if [[ ! -f "$host_bundle/aic-br07-bundle/export/manifest.json" ]]; then
        echo "m9: BR-07 export did not arrive on this machine; the VM was not destroyed"
        br07_status=1
      else
        echo "m9: destroy the lab VM"
        (cd "$lab" && vagrant destroy -f)
        echo "m9: create a new lab VM"
        (cd "$lab" && vagrant up --provider=libvirt)
        echo "m9: BR-07 restore on the new VM"
        copy_stage
        (cd "$lab" && vagrant ssh-config) > "$ssh_config"
        scp -F "$ssh_config" "$host_bundle/aic-br07-bundle.tgz" default:/var/tmp/aic-br07-bundle.tgz
        set +e
        (cd "$lab" && vagrant ssh -c "sudo rm -rf /var/tmp/aic-br07-bundle && sudo tar -C /var/tmp -xzf /var/tmp/aic-br07-bundle.tgz && cd /tmp/aic-m9 && sudo ./clean-install.sh") | tee "$restore_log"
        br07_status="${PIPESTATUS[0]}"
        set -e
      fi
    fi
  fi
else
  echo "m9: BR-07 was not run; set M9_DESTROY_VM=yes to destroy the lab VM" | tee "$restore_log"
fi

commit="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
dirty="$(git status --porcelain 2>/dev/null || true)"
echo "commit ${commit}"
if [[ -n "$dirty" ]]; then
  echo "worktree dirty"
else
  echo "worktree clean"
fi
echo "guest_status ${guest_status}"
echo "br07_status ${br07_status}"
if [[ "$guest_status" -ne 0 || "$br07_status" -ne 0 || -n "$dirty" ]]; then
  echo "M9a is not closed"
  exit 1
fi
echo "M9a guest checks passed on a clean tree"
