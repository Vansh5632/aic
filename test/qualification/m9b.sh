#!/usr/bin/env bash
# M9b runner. Builds once, runs every suite on the lab VM with one configuration,
# and keeps going after a failure. SUITES="m3 m4" runs a subset.
# A subset, a dirty worktree, or a gate that did not run does not close M9b.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M9B_LAB:-$root/lab}"
all_suites="unit m1 m3 m4 m5 m5-runtime m5-hardlink m5b m5b-identity m6 m7 m8 m9 runtime"
suites="${SUITES:-$all_suites}"
logs="${M9B_LOGS:-$(mktemp -d /tmp/aic-m9b-logs.XXXXXX)}"
mkdir -p "$logs"

guest() { (cd "$lab" && vagrant ssh -c "$1" 2>/dev/null); }

if ! (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m9b: the lab VM is not running; nothing was run"
  exit 1
fi

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
bin="$stage/bin"
mkdir -p "$bin"

echo "m9b: compile"
stamp="-X github.com/vansh5632/aic/internal/buildinfo.Commit=$(git rev-parse HEAD)"
CGO_ENABLED=1 go build -ldflags "$stamp" -o "$bin/aicd" ./cmd/aicd
for name in aic aic-fw aic-sidecar aic-gateway; do
  CGO_ENABLED=0 go build -ldflags "$stamp" -o "$bin/$name" "./cmd/$name"
done
CGO_ENABLED=0 go build -o "$bin/aic-m1-driver" ./test/qualification/m1/driver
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
cp lab/pool-args.sh lab/m6-pools.env lab/m7-network.env lab/boot.nft test/qualification/lib.sh "$bin/"

script_for() {
  case "$1" in
    m1) echo m1-gates.sh ;;
    m5-runtime) echo m5/runtime.sh ;;
    m5-hardlink) echo m5/hardlink.sh ;;
    m5b-identity) echo m5b/identity.sh ;;
    runtime) echo m9b/runtime.sh ;;
    *) echo "$1/gates.sh" ;;
  esac
}
for suite in $suites; do
  [[ "$suite" == unit ]] && continue
  cp "test/qualification/$(script_for "$suite")" "$stage/$suite.sh"
  chmod +x "$stage/$suite.sh"
done

# The unit tests count as gate evidence only when they run on the lab VM. Each
# package gets its compiled test next to its source, for the relative paths.
if [[ " $suites " == *" unit "* ]]; then
  echo "m9b: compile the unit tests"
  mkdir -p "$stage/src"
  git ls-files -co --exclude-standard -z -- go.mod internal cmd migrations lab launcher |
    tar --null --ignore-failed-read -T - -cf - | tar -C "$stage/src" -xf -
  for pkg in $(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' ./internal/... ./cmd/...); do
    CGO_ENABLED=1 go test -c -o "$stage/src/${pkg#"$root"/}/unit.test" "$pkg"
  done
fi

echo "m9b: copy to the lab VM"
tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c \
  'sudo rm -rf /var/tmp/aic-m9b && sudo mkdir -p /var/tmp/aic-m9b && sudo tar xzf - -C /var/tmp/aic-m9b && sudo chmod 0755 /var/tmp/aic-m9b /var/tmp/aic-m9b/bin && sudo install -d /vagrant/bin && sudo install -m 0755 /var/tmp/aic-m9b/bin/aic* /vagrant/bin/')

# A start never pulls an image, so the suites need these on the guest first.
guest "for image in alpine:latest debian:bookworm-slim gcr.io/distroless/static-debian12:latest gcr.io/distroless/static:latest; do sudo docker image inspect \$image >/dev/null 2>&1 || sudo docker pull -q \$image >/dev/null; sudo docker image inspect --format '{{index .RepoDigests 0}}' \$image; done" | tee "$logs/images.txt"

failed=""
for suite in $suites; do
  echo "m9b: suite $suite"
  # Each suite gets its own directory, because the scripts expect the binaries
  # next to them.
  set +e
  if [[ "$suite" == unit ]]; then
    guest "cp -r /var/tmp/aic-m9b/src /tmp/aic-unit.\$\$ && cd /tmp/aic-unit.\$\$ && find . -name unit.test | sort | while read -r t; do d=\$(dirname \$t); echo \"PACKAGE \${d#./}\"; (cd \$d && timeout 900 ./unit.test -test.v 2>&1) || echo \"FAIL unit \${d#./}\"; done; rm -rf /tmp/aic-unit.\$\$" |
      tr -d '\r' | awk '/^PACKAGE /{pkg=$2; next} /^--- (PASS|FAIL): /{sub(":","",$2); print $2, "unit", pkg, $3; next} /^PASS$/{next} {print}' >"$logs/$suite.log"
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
  fi
done

echo "commit $(git rev-parse HEAD)"
echo "worktree $([[ -z "$(git status --porcelain)" ]] && echo clean || echo dirty)"
echo "logs $logs"
gates=0
test/qualification/check-gates.sh "$logs" || gates=1
echo "failed suites:${failed:- none}"
[[ -z "$failed" && "$gates" -eq 0 ]]
