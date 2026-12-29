#!/usr/bin/env bash
# M9b runner. Builds once, runs every suite on the lab VM with one configuration,
# and keeps going after a failure. SUITES="m3 m4" runs a subset.
# A subset, a dirty worktree, or a gate that did not run does not close M9b.
# BR-07 restores onto M9B_RESTORE_LAB, a separately provisioned VM. The source
# VM is kept. Power cuts reach only the M9B_LAB libvirt domain.
# The install suite runs on M9B_INSTALL_LAB, a fresh VM. It upgrades from
# M9C_RELEASE using the older M9C_INSTALL scripts.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$root"
export PATH="$PATH:$HOME/go/bin"
lab="${M9B_LAB:-$root/lab}"
restore_lab="${M9B_RESTORE_LAB:-}"
install_lab="${M9B_INSTALL_LAB:-}"
m9c_release="${M9C_RELEASE:-/tmp/aic-m9c-src/dist/aic-release}"
m9c_install="${M9C_INSTALL:-/tmp/aic-m9c-src/install}"
all_suites="unit m2 m1 m3 m4 m5 m5-runtime m5-hardlink m5b m5b-identity m6 m7 m8 m9 runtime reboot drift drift-time recover dns probe launcher storage network expose measure br07 certs logs terminal install"
suites="${SUITES:-$all_suites}"
logs="${M9B_LOGS:-$(mktemp -d /tmp/aic-m9b-logs.XXXXXX)}"

guest() { (cd "$lab" && vagrant ssh -c "$1" 2>/dev/null); }
guest_on() { (cd "$1" && vagrant ssh -c "$2"); }

vagrant_uuid() {
  local id_file="$1/.vagrant/machines/default/libvirt/id"
  [[ -f "$id_file" ]] || return 1
  tr -d '[:space:]' <"$id_file" | tr 'A-F' 'a-f'
}

virsh_domain() {
  local name
  name="$(virsh -q -c qemu:///system domname "$1")" || return 1
  name="$(printf '%s' "$name" | tr -d '\r' | awk 'NF { print; exit }')"
  [[ -n "$name" ]] || return 1
  printf '%s\n' "$name"
}

virsh_uuid() {
  local uuid
  uuid="$(virsh -q -c qemu:///system domuuid "$1")" || return 1
  uuid="$(printf '%s' "$uuid" | tr -d '[:space:]' | tr 'A-F' 'a-f')"
  [[ "$uuid" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || return 1
  printf '%s\n' "$uuid"
}

guest_product_uuid() {
  guest_on "$1" "sudo cat /sys/class/dmi/id/product_uuid" | tr -d '\r[:space:]' | tr 'A-F' 'a-f' | grep -E '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
}

# suite_status prefers the runner's own pass/fail line. A copied log with no
# status file is judged by the same PASS and FAIL lines the runner uses.
suite_status() {
  local dir="$1" suite="$2" line
  if [[ -f "$dir/suites.txt" ]]; then
    while IFS= read -r line || [[ -n "$line" ]]; do
      if [[ "$line" == "$suite "* ]]; then
        printf '%s\n' "${line#* }"
        return 0
      fi
    done <"$dir/suites.txt"
    printf '%s\n' "not run"
    return 0
  fi
  if [[ ! -f "$dir/$suite.log" ]]; then
    printf '%s\n' "not run"
    return 0
  fi
  if grep -q '^FAIL' "$dir/$suite.log" || ! grep -q '^PASS' "$dir/$suite.log"; then
    printf '%s\n' "fail"
  else
    printf '%s\n' "pass"
  fi
}

# worktree_problems prints nothing only when the binaries came from a clean
# worktree that is still clean and still at the same commit.
worktree_problems() {
  git status --porcelain 2>/dev/null || true
  if [[ -n "${built_commit:-}" && "$(git rev-parse HEAD 2>/dev/null || true)" != "$built_commit" ]]; then
    echo "HEAD moved during the run. The binaries were built from $built_commit."
  fi
  if [[ -n "${built_dirty:-}" ]]; then
    echo "The worktree was dirty when the binaries were built."
  fi
}

# write_record writes record.md into the log directory. Gate lines come from
# check-gates.sh. A missing inventory is recorded as unavailable.
write_record() {
  local dir="$1"
  local stamp commit dirty worktree inventory go_ver rust_ver
  local suite status requested gate_status all_ran all_passed ran_failed ran_any
  stamp="$(date -u +%Y-%m-%d)"
  commit="${built_commit:-$(git rev-parse HEAD 2>/dev/null || echo unknown)}"
  dirty="$(worktree_problems)"
  go_ver="$(go version 2>/dev/null || echo "go not on PATH")"
  rust_ver="$(rustc --version 2>/dev/null || echo "rustc not on PATH")"
  if [[ -f "$dir/inventory.txt" ]]; then
    inventory="$(tr -d '\r' <"$dir/inventory.txt")"
  else
    inventory="$(guest "sudo /vagrant/lab/inventory.sh" | tr -d '\r' || true)"
    if [[ -n "$inventory" ]]; then
      printf '%s\n' "$inventory" >"$dir/inventory.txt"
    else
      inventory="inventory unavailable"
    fi
  fi
  if [[ ! -f "$dir/gates.out" ]]; then
    set +e
    test/qualification/check-gates.sh "$dir" >"$dir/gates.out"
    echo "$?" >"$dir/gates.status"
    set -e
  fi
  if [[ -f "$dir/requested.txt" ]]; then
    requested="$(tr '\n' ' ' <"$dir/requested.txt" | sed 's/[[:space:]]*$//')"
  else
    requested=""
    for suite in $all_suites; do
      [[ -f "$dir/$suite.log" ]] && requested="$requested $suite"
    done
    requested="${requested# }"
  fi
  worktree="clean"
  if [[ -n "$dirty" ]]; then
    worktree="dirty. This run does not close M9b.

\`\`\`
${dirty}
\`\`\`"
  fi
  all_ran=1
  ran_failed=0
  ran_any=0
  for suite in $all_suites; do
    status="$(suite_status "$dir" "$suite")"
    if [[ "$status" == "not run" ]]; then
      all_ran=0
    else
      ran_any=1
      if [[ "$status" != "pass" ]]; then
        ran_failed=1
      fi
    fi
  done
  all_passed=0
  if [[ "$all_ran" -eq 1 && "$ran_failed" -eq 0 ]]; then
    all_passed=1
  fi
  gate_status=1
  if [[ -f "$dir/gates.status" && "$(tr -d '[:space:]' <"$dir/gates.status")" == 0 ]]; then
    gate_status=0
  fi
  result="fail"
  if [[ "$all_ran" -eq 1 && "$all_passed" -eq 1 && "$gate_status" -eq 0 && -z "$dirty" ]]; then
    result="pass"
  elif [[ "$ran_any" -eq 1 && "$ran_failed" -eq 0 && "$all_ran" -eq 0 ]]; then
    result="subset pass, does not close M9b"
  elif [[ -n "$dirty" && "$all_ran" -eq 1 && "$all_passed" -eq 1 && "$gate_status" -eq 0 ]]; then
    result="pass, does not close M9b"
  fi
  cat >"$dir/record.md" <<EOF
# M9b qualification ${stamp}

Result: ${result}

This run does not close M9b unless every suite in all_suites ran and passed, every gate passed, and the worktree was clean. A record in the log directory is not the committed qualification file.

- Commit: ${commit}
- Worktree: ${worktree}
- Host Go: ${go_ver}
- Host Rust: ${rust_ver}
- Suites requested: ${requested:-none}
- Suites in all_suites: ${all_suites}

Guest:

\`\`\`
${inventory}
\`\`\`

Suites:

EOF
  for suite in $all_suites; do
    printf -- '- %s: %s\n' "$suite" "$(suite_status "$dir" "$suite")" >>"$dir/record.md"
  done
  cat >>"$dir/record.md" <<EOF

Gates:

\`\`\`
$(cat "$dir/gates.out")
\`\`\`
EOF
  if [[ "$all_ran" -eq 1 && "$all_passed" -eq 1 && "$gate_status" -eq 0 && -z "$dirty" ]]; then
    cat >>"$dir/record.md" <<'EOF'

Every suite in all_suites ran and passed, every gate passed, and the worktree was clean. This log-directory record does not close M9b until it is committed under docs/qualification/.
EOF
  else
    {
      echo
      echo "This run does not close M9b."
      [[ "$all_ran" -eq 1 ]] || echo "Not every suite in all_suites ran."
      [[ "$ran_failed" -eq 0 ]] || echo "Not every suite that ran passed."
      [[ "$gate_status" -eq 0 ]] || echo "Not every gate passed."
      [[ -z "$dirty" ]] || echo "The worktree was dirty."
    } >>"$dir/record.md"
  fi
}

# The record writer can be sourced. Executing this file still runs the suites.
if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  return 0
fi

mkdir -p "$logs"
rm -f "$logs/record.md" "$logs/suites.txt" "$logs/gates.out" "$logs/gates.status" "$logs/inventory.txt" "$logs/requested.txt"
printf '%s\n' $suites >"$logs/requested.txt"

if ! (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m9b: the lab VM is not running; nothing was run"
  exit 1
fi

# Power cuts are bound to the M9B_LAB libvirt UUID. A default of lab_default
# would cut the wrong guest if M9B_LAB is not that VM.
lab_uuid="$(vagrant_uuid "$lab")" || {
  echo "m9b: cannot read the M9B_LAB VM id; nothing was run"
  exit 1
}
domain="$(virsh_domain "$lab_uuid")" || {
  echo "m9b: cannot resolve the M9B_LAB libvirt domain; nothing was run"
  exit 1
}
if [[ "$(virsh_uuid "$domain")" != "$lab_uuid" ]]; then
  echo "m9b: M9B_LAB domain $domain does not match VM id $lab_uuid; nothing was run"
  exit 1
fi
if [[ -n "${M9B_DOMAIN:-}" && "$M9B_DOMAIN" != "$domain" ]]; then
  echo "m9b: M9B_DOMAIN=$M9B_DOMAIN is not the M9B_LAB domain $domain; nothing was run"
  exit 1
fi

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
bin="$stage/bin"
mkdir -p "$bin"

echo "m9b: compile"
built_commit="$(git rev-parse HEAD)"
built_dirty="$(git status --porcelain)"
stamp="-X github.com/vansh5632/aic/internal/buildinfo.Commit=$built_commit"
CGO_ENABLED=1 go build -ldflags "$stamp" -o "$bin/aicd" ./cmd/aicd
for name in aic aic-fw aic-sidecar aic-gateway; do
  CGO_ENABLED=0 go build -ldflags "$stamp" -o "$bin/$name" "./cmd/$name"
done
CGO_ENABLED=0 go build -o "$bin/aic-m1-driver" ./test/qualification/m1/driver
CGO_ENABLED=1 go build -o "$bin/m2-driver" ./test/qualification/m2/driver
CGO_ENABLED=1 go build -o "$bin/m3-sql" ./test/qualification/m3
CGO_ENABLED=1 go build -o "$bin/m4-sql" ./test/qualification/m3
CGO_ENABLED=0 go build -o "$bin/m4-claim" ./test/qualification/m4/claim
CGO_ENABLED=0 go build -o "$bin/m8-serve" ./test/qualification/m8/serve
# The failpoints launcher is built apart so it cannot replace the release binary.
cargo build --release --target x86_64-unknown-linux-musl --manifest-path launcher/Cargo.toml \
  --features failpoints --target-dir target/failpoints
cp target/failpoints/x86_64-unknown-linux-musl/release/aic-launcher "$bin/aic-launcher-failpoints"
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$bin/aic-launcher"
cp -a migrations "$bin/migrations"
cp lab/pool-args.sh lab/m6-pools.env lab/m7-network.env lab/boot.nft test/qualification/lib.sh test/qualification/m9b/powerloss.sh "$bin/"
mkdir -p "$bin/lab"
cp -r lab/systemd lab/pool-args.sh lab/m6-pools.env lab/m7-network.env "$bin/lab/"

script_for() {
  case "$1" in
    m1) echo m1-gates.sh ;;
    m5-runtime) echo m5/runtime.sh ;;
    m5-hardlink) echo m5/hardlink.sh ;;
    m5b-identity) echo m5b/identity.sh ;;
    runtime) echo m9b/runtime.sh ;;
    reboot) echo m9b/reboot.sh ;;
    drift) echo m9b/drift.sh ;;
    drift-time) echo m9b/drift-time.sh ;;
    recover) echo m9b/recover.sh ;;
    dns) echo m9b/dns.sh ;;
    probe) echo m9b/probe.sh ;;
    launcher) echo m9b/launcher.sh ;;
    storage) echo m9b/storage.sh ;;
    network) echo m9b/network.sh ;;
    expose) echo m9b/expose.sh ;;
    measure) echo m9b/measure.sh ;;
    *) echo "$1/gates.sh" ;;
  esac
}
for suite in $suites; do
  [[ "$suite" == unit || "$suite" == br07 || "$suite" == install ]] && continue
  cp "test/qualification/$(script_for "$suite")" "$stage/$suite.sh"
  chmod +x "$stage/$suite.sh"
done
if [[ " $suites " == *" br07 "* ]]; then
  cp test/qualification/m9/prepare-clean.sh test/qualification/m9/clean-install.sh "$stage/"
  chmod +x "$stage/prepare-clean.sh" "$stage/clean-install.sh"
fi

# The unit tests count as gate evidence only when they run on the lab VM. Each
# package gets its compiled test next to its source, for the relative paths.
if [[ " $suites " == *" unit "* ]]; then
  echo "m9b: compile the unit tests"
  mkdir -p "$stage/src"
  git ls-files -co --exclude-standard -z -- go.mod internal cmd migrations lab launcher install test/qualification |
    tar --null --ignore-failed-read -T - -cf - | tar -C "$stage/src" -xf -
  for pkg in $(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' ./internal/... ./cmd/... ./install); do
    CGO_ENABLED=1 go test -c -o "$stage/src/${pkg#"$root"/}/unit.test" "$pkg"
  done
fi

echo "m9b: copy to the lab VM"
tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c \
  'sudo rm -rf /var/tmp/aic-m9b && sudo mkdir -p /var/tmp/aic-m9b && sudo tar xzf - -C /var/tmp/aic-m9b && sudo chmod 0755 /var/tmp/aic-m9b /var/tmp/aic-m9b/bin && sudo install -d /vagrant/bin && sudo install -m 0755 /var/tmp/aic-m9b/bin/aic* /vagrant/bin/')

# A start never pulls an image, so the suites need these on the guest first.
guest "for image in alpine:latest debian:bookworm-slim gcr.io/distroless/static-debian12:latest gcr.io/distroless/static:latest; do sudo docker image inspect \$image >/dev/null 2>&1 || sudo docker pull -q \$image >/dev/null; sudo docker image inspect --format '{{index .RepoDigests 0}}' \$image; done" | tee "$logs/images.txt"

# The reboot suite restarts the VM between its phases. The disk is kept.
boot_id() { guest "cat /proc/sys/kernel/random/boot_id" | tr -d '\r' | grep -E '^[0-9a-f-]{36}$'; }
# restart_vm reboot|cut waits until the guest reports another boot id. Asking for
# the id would delay a power cut, so the last known one is used.
known_boot=""
cut_lab_vm() {
  local live_uuid live_domain
  live_uuid="$(vagrant_uuid "$lab")" || return 1
  live_domain="$(virsh_domain "$live_uuid")" || return 1
  if [[ "$live_uuid" != "$lab_uuid" || "$live_domain" != "$domain" ]]; then
    echo "FAIL power cut refused: M9B_LAB identity changed"
    return 1
  fi
  if [[ "$(virsh_uuid "$domain")" != "$lab_uuid" ]]; then
    echo "FAIL power cut refused: domain $domain is not the M9B_LAB VM"
    return 1
  fi
  if [[ -n "$restore_lab" ]]; then
    local restore_uuid
    restore_uuid="$(vagrant_uuid "$restore_lab" || true)"
    if [[ -n "$restore_uuid" && "$restore_uuid" == "$lab_uuid" ]]; then
      echo "FAIL power cut refused: M9B_RESTORE_LAB is the same VM as M9B_LAB"
      return 1
    fi
  fi
  virsh -q -c qemu:///system destroy "$domain" && virsh -q -c qemu:///system start "$domain"
}
restart_vm() {
  local now
  if [[ "$1" == cut ]]; then
    cut_lab_vm || return 1
  else
    guest "sudo systemctl reboot" || true
  fi
  for _ in $(seq 1 60); do
    sleep 3
    now="$(boot_id)" || continue
    [[ "$now" != "$known_boot" ]] && known_boot="$now" && return 0
  done
  echo "FAIL the VM did not come back after: $1"
  return 1
}
reboot_phase() { guest "sudo bash -c 'cd /var/tmp/aic-m9b/run && timeout 1200 ./gates.sh $1 2>&1'"; }
reboot_suite() {
  local rc=0 phase
  known_boot="$(boot_id)" || return 1
  guest "sudo bash -c 'cd /var/tmp/aic-m9b && rm -rf run && cp -al bin run && cp reboot.sh run/gates.sh && source run/lib.sh && lab_reset && ./run/gates.sh cleanup; lab_clear_scratch && cd run && timeout 1200 ./gates.sh setup 2>&1'" || rc=1
  for phase in "reboot clean" "cut cut" "reboot held" "reboot broken"; do
    # A failed phase does not leave the state the next one needs.
    if [[ "$rc" -ne 0 ]]; then
      echo "FAIL phase ${phase#* } was not run"
      continue
    fi
    { restart_vm "${phase% *}" && reboot_phase "${phase#* }"; } || rc=1
  done
  # M9B_KEEP leaves the state of a failed run for inspection.
  [[ "$rc" -ne 0 && -n "${M9B_KEEP:-}" ]] || reboot_phase cleanup
  return "$rc"
}
power_phase() { guest "sudo bash -c 'cd /var/tmp/aic-m9b/run && timeout 1200 ./powerloss.sh $1 2>&1'"; }
storage_suite() {
  local rc=0
  guest "sudo bash -c 'cd /var/tmp/aic-m9b && rm -rf run && cp -al bin run && cp storage.sh run/gates.sh && source run/lib.sh && lab_reset && lab_clear_scratch && cd run && timeout 3600 ./gates.sh 2>&1; rc=\$?; lab_reset; exit \$rc'" || rc=1
  known_boot="$(boot_id)" || return 1
  if [[ "$rc" -eq 0 ]]; then
    guest "sudo bash -c 'cd /var/tmp/aic-m9b/run && source ./lib.sh && lab_reset && lab_clear_scratch && timeout 1200 ./powerloss.sh setup-import 2>&1'" || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    { restart_vm cut && power_phase recover-import; } || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    power_phase setup-backup || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    { restart_vm cut && power_phase recover-backup; } || rc=1
  fi
  [[ "$rc" -ne 0 && -n "${M9B_KEEP:-}" ]] || power_phase cleanup
  return "$rc"
}

copy_stage_to() {
  tar -C "$stage" -czf - . | (cd "$1" && vagrant ssh -c \
    'sudo rm -rf /var/tmp/aic-m9b && sudo mkdir -p /var/tmp/aic-m9b && sudo tar xzf - -C /var/tmp/aic-m9b && sudo chmod 0755 /var/tmp/aic-m9b /var/tmp/aic-m9b/bin && sudo install -d /vagrant/bin && sudo install -m 0755 /var/tmp/aic-m9b/bin/aic* /vagrant/bin/')
}

same_restore_pins() {
  local name
  for name in Vagrantfile versions.env provision.sh boot.nft m6-pools.env m7-network.env pool-args.sh; do
    if [[ ! -f "$restore_lab/$name" ]] || ! cmp -s "$lab/$name" "$restore_lab/$name"; then
      echo "FAIL BR-07 restore lab pin differs: $name"
      return 1
    fi
  done
  return 0
}

guest_bin_hash() {
  guest_on "$1" "sudo sha256sum /var/tmp/aic-m9b/bin/$2" | tr -d '\r' | awk '{ print $1; exit }'
}

# br07_guest strips CR from guest stdout and returns the remote status.
br07_guest() {
  local status
  guest_on "$1" "$2" | tr -d '\r'
  status="${PIPESTATUS[0]}"
  return "$status"
}

br07_guest_line() {
  br07_guest "$1" "$2" | awk 'NF { print; exit }'
}

ssh_config_to() {
  (cd "$1" && vagrant ssh-config) >"$2"
}

bundle_complete() {
  [[ -f "$1/export/manifest.json" && -f "$1/old-certs/client.crt" && -f "$1/meta.env" ]]
}

br07_suite() {
  local rc=0 out host_bundle ssh_cfg restore_uuid restore_domain
  local source_product restore_product name host_hash source_hash restore_hash
  local restore_clean restore_host line found
  out="$(mktemp)" || { echo "FAIL BR-07 cannot create a log"; return 1; }
  host_bundle="$(mktemp -d)" || { echo "FAIL BR-07 cannot create a bundle directory"; rm -f "$out"; return 1; }
  ssh_cfg="$(mktemp)" || { echo "FAIL BR-07 cannot create an SSH config"; rm -rf "$out" "$host_bundle"; return 1; }

  br07_fail() {
    echo "FAIL BR-07 $*" >>"$out"
    rc=1
  }

  if [[ -z "$restore_lab" ]]; then
    br07_fail "M9B_RESTORE_LAB is not set"
  elif [[ ! -d "$restore_lab" ]]; then
    br07_fail "M9B_RESTORE_LAB is missing"
  elif [[ "$(cd "$lab" && pwd -P)" == "$(cd "$restore_lab" && pwd -P)" ]]; then
    br07_fail "restore lab is the source lab"
  elif ! (cd "$restore_lab" && vagrant status 2>/dev/null | grep -q 'running'); then
    br07_fail "the restore VM is not running"
  elif ! same_restore_pins >>"$out"; then
    rc=1
  else
    restore_uuid="$(vagrant_uuid "$restore_lab" || true)"
    restore_domain=""
    [[ -n "$restore_uuid" ]] && restore_domain="$(virsh_domain "$restore_uuid" || true)"
    source_product="$(guest_product_uuid "$lab" || true)"
    restore_product="$(guest_product_uuid "$restore_lab" || true)"
    restore_host="$(br07_guest_line "$restore_lab" "hostname" || true)"
    restore_clean="$(br07_guest_line "$restore_lab" "if sudo test -e /var/lib/aic/aic.db || sudo test -e /var/lib/aic/ca/ca.crt; then echo dirty; else echo clean; fi" || true)"
    if [[ -z "$restore_uuid" ]]; then
      br07_fail "cannot read the restore VM id"
    elif [[ "$restore_uuid" == "$lab_uuid" ]]; then
      br07_fail "restore VM id matches the source VM"
    elif [[ -z "$restore_domain" || "$restore_domain" == "$domain" ]]; then
      br07_fail "restore domain is missing or matches the source domain"
    elif [[ "$(virsh_uuid "$restore_domain" || true)" != "$restore_uuid" ]]; then
      br07_fail "restore domain does not match its VM id"
    elif [[ -z "$source_product" || -z "$restore_product" ]]; then
      br07_fail "product UUID was not readable"
    elif [[ "$source_product" == "$restore_product" ]]; then
      br07_fail "restore product UUID matches the source VM"
    elif [[ "$restore_host" != "aic-lab" ]]; then
      br07_fail "restore hostname is ${restore_host:-missing}"
    elif [[ "$restore_clean" != "clean" ]]; then
      br07_fail "restore target is not a clean installation"
    else
      echo "PASS BR-07 the restore VM is a distinct clean installation" >>"$out"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    echo "m9b: BR-07 prepare export on the source VM" >>"$out"
    if ! br07_guest "$lab" "sudo bash -c 'cd /var/tmp/aic-m9b && source bin/lib.sh && lab_reset && lab_clear_scratch && rm -rf br07 && mkdir -p br07 && cp -a bin/. br07/ && cp prepare-clean.sh br07/ && chmod +x br07/prepare-clean.sh && cd br07 && timeout 1200 ./prepare-clean.sh 2>&1'" >>"$out" ||
      grep -q '^FAIL' "$out"; then
      br07_fail "source export failed; restore was not run"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    echo "m9b: copy the export off the source VM" >>"$out"
    if ! ssh_config_to "$lab" "$ssh_cfg"; then
      br07_fail "cannot read the source SSH config"
    elif ! br07_guest "$lab" "sudo rm -f /var/tmp/aic-br07-bundle.tgz && sudo tar -C /var/tmp -czf /var/tmp/aic-br07-bundle.tgz aic-br07-bundle && sudo chown vagrant:vagrant /var/tmp/aic-br07-bundle.tgz" >>"$out"; then
      br07_fail "cannot pack the export on the source VM"
    elif ! scp -F "$ssh_cfg" default:/var/tmp/aic-br07-bundle.tgz "$host_bundle/aic-br07-bundle.tgz"; then
      br07_fail "export did not arrive on this machine"
    elif ! tar -C "$host_bundle" -xzf "$host_bundle/aic-br07-bundle.tgz"; then
      br07_fail "export bundle could not be unpacked on this machine"
    elif ! bundle_complete "$host_bundle/aic-br07-bundle"; then
      br07_fail "export bundle is incomplete on this machine"
    else
      echo "PASS BR-07 the export left the source VM" >>"$out"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    echo "m9b: copy the staged binaries to the restore VM" >>"$out"
    if ! copy_stage_to "$restore_lab" >>"$out"; then
      br07_fail "staged binaries did not copy to the restore VM"
    else
      for name in aicd aic aic-fw aic-sidecar aic-gateway aic-launcher m4-claim; do
        host_hash="$(sha256sum "$bin/$name" | awk '{ print $1 }')"
        source_hash="$(guest_bin_hash "$lab" "$name" || true)"
        restore_hash="$(guest_bin_hash "$restore_lab" "$name" || true)"
        if [[ -z "$host_hash" || "$source_hash" != "$host_hash" || "$restore_hash" != "$host_hash" ]]; then
          br07_fail "staged binary $name does not match on both VMs"
        fi
      done
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    echo "m9b: BR-07 restore on the distinct clean VM" >>"$out"
    if ! ssh_config_to "$restore_lab" "$ssh_cfg"; then
      br07_fail "cannot read the restore SSH config"
    elif ! scp -F "$ssh_cfg" "$host_bundle/aic-br07-bundle.tgz" default:/var/tmp/aic-br07-bundle.tgz; then
      br07_fail "export did not copy to the restore VM"
    elif ! br07_guest "$restore_lab" "sudo rm -rf /var/tmp/aic-br07-bundle && sudo tar -C /var/tmp -xzf /var/tmp/aic-br07-bundle.tgz && sudo bash -c 'cd /var/tmp/aic-m9b && rm -rf br07 && mkdir -p br07 && cp -a bin/. br07/ && cp clean-install.sh br07/ && chmod +x br07/clean-install.sh && cd br07 && timeout 1200 ./clean-install.sh 2>&1'" >>"$out" ||
      grep -q '^FAIL' "$out"; then
      br07_fail "restore on the clean installation failed"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    if ! (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
      br07_fail "the source VM is not running after restore"
    elif [[ "$(vagrant_uuid "$lab" || true)" != "$lab_uuid" ]]; then
      br07_fail "the source VM id changed"
    elif [[ "$(guest_product_uuid "$lab" || true)" != "$source_product" ]]; then
      br07_fail "the source product UUID changed"
    else
      echo "PASS BR-07 the source VM was preserved" >>"$out"
    fi
  fi

  # A skipped or incomplete restore must not look like a pass.
  if [[ "$rc" -eq 0 ]]; then
    for line in \
      'PASS BR-07 the restore VM is a distinct clean installation' \
      'PASS BR-07 source export became AVAILABLE' \
      'PASS BR-07 export and old sidecar certificate are ready to leave the VM' \
      'PASS BR-07 the export left the source VM' \
      'PASS BR-07 restore published onto the clean installation' \
      'PASS BR-07 checksums and Git state match' \
      'PASS BR-07 every restored environment is stopped' \
      'PASS BR-07 the environment started and read its data' \
      'PASS BR-07 the source VM was preserved'; do
      if ! grep -Fxq -- "$line" "$out"; then
        br07_fail "missing evidence: $line"
      fi
    done
    found=0
    while IFS= read -r line || [[ -n "$line" ]]; do
      [[ "$line" == 'PASS BR-07 the server refused the old sidecar certificate (rejected:'*') and accepted the new one' ]] && found=1
    done <"$out"
    if [[ "$found" -ne 1 ]]; then
      br07_fail "missing evidence: PASS BR-07 the server refused the old sidecar certificate (rejected:*) and accepted the new one"
    fi
    if grep -q '^FAIL' "$out"; then
      rc=1
    fi
  fi

  cat "$out"
  rm -rf "$out" "$host_bundle" "$ssh_cfg"
  return "$rc"
}

write_install_fill() {
  local dest="$1"
  {
    cat lab/m6-pools.env lab/m7-network.env | sed 's/^PROBE_LEVEL=/PROBE_CGROUP_LEVEL=/' | grep -vE '^(GATEWAY_SOCKET|GATEWAY_USER)='
    cat <<'F'
JOB_CANCEL_GRACE=10s
RUNTIME_STOP_GRACE=15s
TERMINATION_VERIFY=5s
JOB_UID=65534
JOB_GID=65534
SIDECAR_IMAGE=debian:bookworm-slim
SIDECAR_CPU_MILLIS=100
SIDECAR_MEMORY_BYTES=67108864
SIDECAR_PIDS=64
SIDECAR_REDIAL=1s
SIDECAR_CERT_LIFETIME=24h
SIDECAR_CERT_RENEW_BEFORE=1h
CONTROL_PORT=7443
GIT_CLONE_TIMEOUT=60s
REMAP_USER=dockremap
PROJECT_UID_BASE=1
PROJECT_GID_BASE=1
PROJECT_ID_COUNT=65534
EXPORT_ROOT=/var/tmp/aic-exports
CONNECT_TIMEOUT=2s
IDLE_TIMEOUT=30s
BUFFER_BYTES=32768
TERMINAL_HANGUP_GRACE=5s
TERMINAL_MAX_PER_ENVIRONMENT=4
TERMINAL_MAX_MESSAGE_BYTES=65536
F
  } >"$dest"
}

install_boot_id() {
  guest_on "$install_lab" "cat /proc/sys/kernel/random/boot_id" | tr -d '\r' | grep -E '^[0-9a-f-]{36}$'
}

restart_install_vm() {
  local boot now
  boot="$(install_boot_id)" || return 1
  guest_on "$install_lab" "sudo systemctl reboot" || true
  for _ in $(seq 1 60); do
    sleep 3
    now="$(install_boot_id)" || continue
    [[ "$now" != "$boot" ]] && return 0
  done
  echo "FAIL the install VM did not come back after reboot"
  return 1
}

install_guest() {
  guest_on "$install_lab" "$1" | tr -d '\r'
}

install_suite() {
  local rc=0 out stage_install install_uuid install_domain source_product install_product
  out="$(mktemp)" || { echo "FAIL install cannot create a log"; return 1; }
  stage_install="$(mktemp -d)" || { echo "FAIL install cannot create a stage"; rm -f "$out"; return 1; }

  install_fail() {
    echo "FAIL install $*" >>"$out"
    rc=1
  }

  if [[ -z "$install_lab" ]]; then
    install_fail "M9B_INSTALL_LAB is not set"
  elif [[ ! -d "$install_lab" ]]; then
    install_fail "M9B_INSTALL_LAB is missing"
  elif [[ "$(cd "$lab" && pwd -P)" == "$(cd "$install_lab" && pwd -P)" ]]; then
    install_fail "install lab is the source lab"
  elif [[ -n "$restore_lab" && -d "$restore_lab" && "$(cd "$restore_lab" && pwd -P)" == "$(cd "$install_lab" && pwd -P)" ]]; then
    install_fail "install lab is the restore lab"
  elif ! (cd "$install_lab" && vagrant status 2>/dev/null | grep -q 'running'); then
    install_fail "the install VM is not running"
  elif [[ ! -d "$m9c_release" ]]; then
    install_fail "M9C_RELEASE is missing"
  elif [[ ! -d "$m9c_install" ]]; then
    install_fail "M9C_INSTALL is missing"
  else
    install_uuid="$(vagrant_uuid "$install_lab" || true)"
    install_domain=""
    [[ -n "$install_uuid" ]] && install_domain="$(virsh_domain "$install_uuid" || true)"
    source_product="$(guest_product_uuid "$lab" || true)"
    install_product="$(guest_product_uuid "$install_lab" || true)"
    if [[ -z "$install_uuid" || "$install_uuid" == "$lab_uuid" ]]; then
      install_fail "install VM id is missing or matches the source VM"
    elif [[ -z "$install_domain" || "$install_domain" == "$domain" ]]; then
      install_fail "install domain is missing or matches the source domain"
    elif [[ -z "$source_product" || -z "$install_product" || "$source_product" == "$install_product" ]]; then
      install_fail "install product UUID is missing or matches the source VM"
    elif [[ "$(install_guest "hostname" | awk 'NF { print; exit }')" != "aic-lab" ]]; then
      install_fail "install hostname is not aic-lab"
    elif [[ "$(install_guest "if sudo test -e /usr/lib/aic/aicd || sudo test -e /var/lib/aic/platform; then echo dirty; else echo clean; fi" | awk 'NF { print; exit }')" != "clean" ]]; then
      install_fail "install VM is not a fresh installation"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    echo "m9b: build the current release" >>"$out"
    if ! make -s release >>"$out" 2>&1; then
      install_fail "make release failed"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    cp -a dist/aic-release "$stage_install/release"
    cp -a "$m9c_release" "$stage_install/m9c"
    cp -a install "$stage_install/install"
    cp -a "$m9c_install" "$stage_install/m9c-install"
    cp test/qualification/install/gates.sh "$stage_install/gates.sh"
    write_install_fill "$stage_install/fill.env"
    if ! tar -C "$stage_install" -czf - . | (cd "$install_lab" && vagrant ssh -c \
      'sudo rm -rf /var/tmp/aic-install && sudo install -d -m 0755 /var/tmp/aic-install && sudo tar xzf - -C /var/tmp/aic-install && sudo install -d -m 0700 /var/tmp/aic-exports' >>"$out"); then
      install_fail "install files did not copy to the install VM"
    fi
  fi

  if [[ "$rc" -eq 0 ]]; then
    install_guest "for image in alpine:latest debian:bookworm-slim; do sudo docker image inspect \$image >/dev/null 2>&1 || sudo docker pull -q \$image >/dev/null; done" >>"$out" || install_fail "install VM images are missing"
  fi

  run_install_phase() {
    local phase="$1"
    install_guest "sudo bash -c 'cd /var/tmp/aic-install && AIC_INSTALL_FILL=\$PWD/fill.env M9C_RELEASE=\$PWD/m9c M9C_INSTALL=\$PWD/m9c-install AIC_INSTALL_SRC=\$PWD/install AIC_INSTALL_PHASE=$phase timeout 1800 bash ./gates.sh 2>&1'"
  }

  if [[ "$rc" -eq 0 ]]; then
    run_install_phase "" >>"$out" || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    restart_install_vm >>"$out" || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    run_install_phase "after-reboot" >>"$out" || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    restart_install_vm >>"$out" || rc=1
  fi
  if [[ "$rc" -eq 0 ]]; then
    run_install_phase "after-uninstall-reboot" >>"$out" || rc=1
  fi

  if grep -q '^FAIL' "$out"; then
    rc=1
  fi
  cat "$out"
  rm -rf "$out" "$stage_install"
  return "$rc"
}

failed=""
for suite in $suites; do
  echo "m9b: suite $suite"
  # Each suite gets its own directory, because the scripts expect the binaries
  # next to them.
  set +e
  if [[ "$suite" == unit ]]; then
    guest "cp -r /var/tmp/aic-m9b/src /tmp/aic-unit.\$\$ && cd /tmp/aic-unit.\$\$ && find . -name unit.test | sort | while read -r t; do d=\$(dirname \$t); echo \"PACKAGE \${d#./}\"; (cd \$d && timeout 900 ./unit.test -test.v </dev/null 2>&1) || echo \"FAIL unit \${d#./}\"; done; rm -rf /tmp/aic-unit.\$\$" |
      tr -d '\r' | awk '/^PACKAGE /{pkg=$2; next} /^--- (PASS|FAIL): /{sub(":","",$2); print $2, "unit", pkg, $3; next} /^PASS$/{next} {print}' >"$logs/$suite.log"
  elif [[ "$suite" == reboot ]]; then
    reboot_suite >"$logs/$suite.log"
  elif [[ "$suite" == storage ]]; then
    storage_suite >"$logs/$suite.log"
  elif [[ "$suite" == br07 ]]; then
    br07_suite >"$logs/$suite.log"
  elif [[ "$suite" == install ]]; then
    install_suite >"$logs/$suite.log"
  else
    guest "sudo bash -c 'cd /var/tmp/aic-m9b && rm -rf run && cp -al bin run && cp $suite.sh run/gates.sh && source run/lib.sh && lab_reset && lab_clear_scratch && cd run && timeout 3600 ./gates.sh 2>&1; rc=\$?; lab_reset; exit \$rc'" >"$logs/$suite.log"
  fi
  rc=$?
  set -e
  echo "suite $suite exit $rc pass $(grep -c '^PASS' "$logs/$suite.log" || true) fail $(grep -c '^FAIL' "$logs/$suite.log" || true)"
  grep '^FAIL' "$logs/$suite.log" || true
  # A suite that proved nothing did not pass.
  if [[ "$rc" -ne 0 ]] || grep -q '^FAIL' "$logs/$suite.log" || ! grep -q '^PASS' "$logs/$suite.log"; then
    failed="$failed $suite"
    printf '%s fail\n' "$suite" >>"$logs/suites.txt"
  else
    printf '%s pass\n' "$suite" >>"$logs/suites.txt"
  fi
done

commit="$built_commit"
dirty="$(worktree_problems)"
inventory="$(guest "sudo /vagrant/lab/inventory.sh" | tr -d '\r' || true)"
if [[ -n "$inventory" ]]; then
  printf '%s\n' "$inventory" >"$logs/inventory.txt"
fi
if [[ -z "$commit" ]]; then
  echo "commit unknown"
  echo "worktree unknown"
  echo "logs $logs"
  gates=0
  set +e
  test/qualification/check-gates.sh "$logs" >"$logs/gates.out"
  gates=$?
  set -e
  echo "$gates" >"$logs/gates.status"
  cat "$logs/gates.out"
  write_record "$logs" || true
  echo "record $logs/record.md"
  echo "failed suites:${failed:- none}"
  exit 1
fi
echo "commit ${commit}"
if [[ -n "$dirty" ]]; then
  echo "worktree dirty"
else
  echo "worktree clean"
fi
echo "logs $logs"
gates=0
set +e
test/qualification/check-gates.sh "$logs" >"$logs/gates.out"
gates=$?
set -e
echo "$gates" >"$logs/gates.status"
cat "$logs/gates.out"
record=0
write_record "$logs" || record=1
echo "record $logs/record.md"
echo "failed suites:${failed:- none}"
[[ -z "$failed" && "$gates" -eq 0 && -z "$dirty" && "$record" -eq 0 ]]
