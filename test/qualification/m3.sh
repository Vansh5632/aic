#!/usr/bin/env bash
# Compile M3 tests and run them in the existing lab VM.
# The VM belongs to the main checkout's lab directory. This worktree has no
# second VM. The guest receives the compiled binaries over ssh.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M3_LAB:-/home/vansh5632/aic/lab}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

echo "m3: compile"
CGO_ENABLED=1 go test -c -o "$stage/store.test" ./internal/store
CGO_ENABLED=1 go test -c -o "$stage/lifecycle.test" ./internal/lifecycle
CGO_ENABLED=1 go test -c -o "$stage/journal.test" ./internal/journal
CGO_ENABLED=1 go test -c -o "$stage/admission.test" ./internal/admission
CGO_ENABLED=1 go test -c -o "$stage/api.test" ./internal/api
CGO_ENABLED=1 go build -o "$stage/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$stage/aic" ./cmd/aic
CGO_ENABLED=0 go build -o "$stage/aic-sidecar" ./cmd/aic-sidecar
CGO_ENABLED=1 go build -o "$stage/m3-sql" ./test/qualification/m3
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$stage/aic-launcher"
cp test/qualification/m3/gates.sh "$stage/gates.sh"
chmod +x "$stage/gates.sh"
cp -a migrations "$stage/migrations"

echo "m3: run in the lab VM"
guest_log="$(mktemp)"
set +e
tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c 'rm -rf /tmp/aic-m3 && mkdir -p /tmp/aic-m3 && tar xzf - -C /tmp/aic-m3 && cd /tmp/aic-m3 && ./store.test -test.count=1 && ./lifecycle.test -test.count=1 && ./journal.test -test.count=1 && ./admission.test -test.count=1 && ./api.test -test.count=1 && ./gates.sh') | tee "$guest_log"
guest_status="${PIPESTATUS[1]}"
set -e

inventory="$(cd "$lab" && vagrant ssh -c 'sudo /vagrant/lab/inventory.sh' || true)"
commit="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
dirty="$(git status --porcelain 2>/dev/null || true)"
rust="$(cargo test --offline --manifest-path launcher/Cargo.toml --lib log::tests 2>&1 | tail -20)"
if [[ "$guest_status" -eq 0 ]]; then
  result="pass"
else
  result="fail"
fi
worktree="clean"
if [[ -n "$dirty" ]]; then
  result="${result}, does not close the milestone"
  worktree="dirty. This run does not close the milestone.

\`\`\`
${dirty}
\`\`\`"
fi
stamp="$(date -u +%Y-%m-%d)"
out="docs/qualification/m3-${stamp}.md"
mkdir -p docs/qualification
cat > "$out" <<EOF
# M3 qualification ${stamp}

Result: ${result}

The gates ran in the lab VM that already belonged to \`${lab}\`. This worktree did not start a second VM.

- Commit: ${commit}
- Worktree: ${worktree}
- Go: $(go version)
- Rust: $(rustc --version 2>/dev/null || echo "rustc not on PATH")

Guest:

\`\`\`
${inventory}
\`\`\`

Launcher log-read test on the host:

\`\`\`
${rust}
\`\`\`

Guest output:

\`\`\`
$(cat "$guest_log")
\`\`\`
EOF

echo "wrote $out (guest status $guest_status)"
exit "$guest_status"
