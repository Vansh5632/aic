#!/usr/bin/env bash
# Run the M2 qualification gates inside the lab VM and write the result file.
# The guest has no Go toolchain. This script compiles the test binaries on the
# host, copies them with the SQL migrations, and runs them in the guest.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

echo "m2: compile test binaries"
CGO_ENABLED=1 go test -c -o "$stage/store.test" ./internal/store
CGO_ENABLED=1 go test -c -o "$stage/lifecycle.test" ./internal/lifecycle
CGO_ENABLED=1 go test -c -o "$stage/journal.test" ./internal/journal
CGO_ENABLED=1 go test -c -o "$stage/admission.test" ./internal/admission
CGO_ENABLED=1 go test -c -o "$stage/api.test" ./internal/api
CGO_ENABLED=1 go build -o "$stage/m2-driver" ./test/qualification/m2/driver
CGO_ENABLED=1 go build -o "$stage/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$stage/aic" ./cmd/aic
cp -a migrations "$stage/migrations"
printf 'module local\n\ngo 1.24.3\n' > "$stage/go.mod"

echo "m2: run gates in the lab VM"
guest_log="$(mktemp)"
tar -C "$stage" -czf - . | (cd "$root/lab" && vagrant ssh -c 'rm -rf /tmp/aic-m2 && mkdir -p /tmp/aic-m2 && tar xzf - -C /tmp/aic-m2 && cd /tmp/aic-m2 && ./store.test -test.v -test.count=1 && ./lifecycle.test -test.v -test.count=1 && ./journal.test -test.v -test.count=1 && ./admission.test -test.v -test.count=1 && ./api.test -test.v -test.count=1 && ./m2-driver') | tee "$guest_log"

inventory="$(cd "$root/lab" && vagrant ssh -c 'sudo /vagrant/lab/inventory.sh')"
commit="unknown"
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  commit="$(git rev-parse HEAD)"
fi
dirty="$(git status --porcelain 2>/dev/null || true)"
result="pass"
worktree="clean"
if [[ -n "$dirty" ]]; then
  result="pass, does not close the milestone"
  worktree="dirty. This run does not close the milestone.

\`\`\`
${dirty}
\`\`\`"
fi
stamp="$(date -u +%Y-%m-%d)"
out="docs/qualification/m2-${stamp}.md"
mkdir -p docs/qualification
cat > "$out" <<EOF
# M2 qualification ${stamp}

Result: ${result}

- Commit: ${commit}
- Worktree: ${worktree}
- Go: $(go version)
- Rust: $(rustc --version 2>/dev/null || echo "rustc not on PATH")
- Guest compiler: none. The lab VM has no Go toolchain, gcc, or SQLite development headers. The binaries are cgo builds that link only libc, and they executed in the guest.

Guest:

\`\`\`
${inventory}
\`\`\`

Gate output:

\`\`\`
$(cat "$guest_log")
\`\`\`

Gates:

- Required SQLite settings are verified at startup: pass
- aicd was killed and restarted; workspace, project, and environment rows were read back through the CLI: pass
- Killed write loop then PRAGMA integrity_check returns ok: pass
- Cross-project reference is rejected: pass
- Concurrent admission cannot create two active jobs: pass
- Duplicate idempotency key with a different fingerprint is rejected: pass
- Matching fingerprint returns the original operation: pass
- Illegal state value is rejected: pass
- Terminal job and journal outcomes cannot be overwritten: pass
- Session epoch cannot decrease and runtime generation cannot be reused: pass
- Permitted and prohibited lifecycle transitions are tested: pass
- Natural success during cancellation stays SUCCEEDED: pass
- Timeout expiration alone does not record TIMED_OUT: pass
- LOST requires all four conditions: pass
- Intent is committed before EXECUTING, and EXECUTING before the effect: pass
- An UNCERTAIN launch is not repeated: pass
- Journal boundaries resume through the same idempotency key: pass

Physical Docker and launcher crash recovery stay with M3 and M4.
EOF
rm -f "$guest_log"

echo "wrote ${out}"
