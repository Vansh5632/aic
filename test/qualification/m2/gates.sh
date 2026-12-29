#!/usr/bin/env bash
# M2 driver gates. The unit suite already ran the Go tests. This suite kills
# and restarts aicd, then checks that the database stayed intact.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; }

if [[ ! -x "$dir/m2-driver" || ! -x "$dir/aicd" || ! -x "$dir/aic" ]]; then
  fail "m2 driver binaries are missing"
  exit 1
fi
if [[ ! -d "$dir/migrations" ]]; then
  fail "migrations are missing"
  exit 1
fi
if [[ ! -x "$dir/aic-launcher" || ! -x "$dir/aic-sidecar" || ! -x "$dir/aic-fw" ]]; then
  fail "m2 daemon binaries are missing"
  exit 1
fi

# The driver finds migrations by walking up to a go.mod. The guest has no Go
# toolchain; this file is only that marker.
if [[ ! -f "$dir/go.mod" ]]; then
  printf 'module local\n\ngo 1.24.3\n' >"$dir/go.mod"
fi

tmp="$(mktemp -d)"
mkdir -m 0700 "$tmp/storage" "$tmp/import" "$tmp/ca"
cleanup() {
  rm -rf "$tmp" "$dir/aicd.args" "$dir/go.mod"
}
trap cleanup EXIT

# Current aicd requires the same lab configuration as the other suites. These
# values are the lab fixture. They are not compiled defaults.
{
  printf '%s\n' \
    --launcher "$dir/aic-launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$dir/aic-sidecar" --sidecar-image debian:bookworm-slim \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$tmp/ca" \
    --storage-root "$tmp/storage" --import-root "$tmp/import" --git-clone-timeout 60s
  printf '%s\n' "${LAB_ARGS[@]}"
} >"$dir/aicd.args"

if "$dir/m2-driver"; then
  pass "m2 driver killed and restarted aicd and the database stayed intact"
  exit 0
fi
fail "m2 driver"
exit 1
