#!/usr/bin/env bash
# Run the M0 lab gate. Write the qualification record only after it passes.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"

make lab-test

inventory="$(cd lab && vagrant ssh -c 'sudo /vagrant/lab/inventory.sh')"
commit="unknown"
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  commit="$(git rev-parse HEAD)"
fi

stamp="$(date -u +%Y-%m-%d)"
out="docs/qualification/m0-${stamp}.md"
mkdir -p docs/qualification
cat > "$out" <<EOF
# M0 qualification ${stamp}

Result: pass

- Commit: ${commit}
- Go: $(go version)
- Rust: $(rustc --version)

Guest:

\`\`\`
${inventory}
\`\`\`

Gates from \`lab/check.sh\`:

- Docker server version matches the pin: pass
- Cgroup driver systemd: pass
- Cgroup version 2: pass
- iptables uses nf_tables: pass
- XFS project quota on /var/lib/aic: pass
- aic-launcher runs in alpine and distroless: pass
- aic version call over the Unix socket: pass
EOF

echo "wrote ${out}"
