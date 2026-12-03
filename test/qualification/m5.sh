#!/usr/bin/env bash
# Compile M5a tests and run the storage gates.
# Lab VM execution is attempted when the existing lab VM answers. A missing VM is reported and is not a pass.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M5_LAB:-/home/vansh5632/aic/lab}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

echo "m5: compile"
CGO_ENABLED=1 go test -c -o "$stage/storage.test" ./internal/storage
CGO_ENABLED=1 go build -o "$stage/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$stage/aic" ./cmd/aic
cp test/qualification/m5/gates.sh "$stage/gates.sh"
chmod +x "$stage/gates.sh"
cp -a migrations "$stage/migrations"

echo "m5: host unit tests"
"$stage/storage.test" -test.count=1

echo "m5: host gates"
M5_AICD="$stage/aicd" M5_AIC="$stage/aic" M5_MIGRATIONS="$stage/migrations" "$stage/gates.sh"

if [[ -d "$lab" ]] && (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m5: lab VM is running; guest gates"
  tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c 'rm -rf /tmp/aic-m5 && mkdir -p /tmp/aic-m5 && tar xzf - -C /tmp/aic-m5 && cd /tmp/aic-m5 && ./storage.test -test.count=1 && ./gates.sh')
else
  echo "m5: lab VM is not running; guest gates were not run"
fi
