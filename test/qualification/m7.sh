#!/usr/bin/env bash
# Compile the M7 binaries and run the guest checks.
# A missing VM is recorded as not run. It is not a pass.
# A dirty worktree does not close M7.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M7_LAB:-/home/vansh5632/aic/lab}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

echo "m7: compile"
CGO_ENABLED=1 go build -o "$stage/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$stage/aic" ./cmd/aic
CGO_ENABLED=0 go build -o "$stage/aic-fw" ./cmd/aic-fw
CGO_ENABLED=0 go build -o "$stage/aic-sidecar" ./cmd/aic-sidecar
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$stage/aic-launcher"
cp test/qualification/m7/gates.sh "$stage/gates.sh"
chmod +x "$stage/gates.sh"
cp -a migrations "$stage/migrations"
cp lab/pool-args.sh lab/m6-pools.env lab/m7-network.env lab/boot.nft "$stage/"

guest_log="$(mktemp)"
guest_status=1
if [[ -d "$lab" ]] && (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m7: lab VM is running"
  set +e
  tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c "rm -rf /tmp/aic-m7 && mkdir -p /tmp/aic-m7 && tar xzf - -C /tmp/aic-m7 && cd /tmp/aic-m7 && sudo ./gates.sh") | tee "$guest_log"
  guest_status="${PIPESTATUS[1]}"
  set -e
else
  echo "m7: lab VM is not running; guest gates were not run" | tee "$guest_log"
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
if [[ "$guest_status" -ne 0 || -n "$dirty" ]]; then
  echo "M7 is not closed"
  exit 1
fi
echo "M7 guest checks passed on a clean tree"
