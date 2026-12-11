#!/usr/bin/env bash
# Compile the M6 binaries and run VG-07 through VG-14 on the lab VM.
# A missing VM is recorded as not run. It is not a pass.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M6_LAB:-/home/vansh5632/aic/lab}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

echo "m6: compile"
CGO_ENABLED=1 go build -o "$stage/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$stage/aic" ./cmd/aic
CGO_ENABLED=0 go build -o "$stage/aic-sidecar" ./cmd/aic-sidecar
make -s target/x86_64-unknown-linux-musl/release/aic-launcher
cp target/x86_64-unknown-linux-musl/release/aic-launcher "$stage/aic-launcher"
cp test/qualification/m6/gates.sh "$stage/gates.sh"
chmod +x "$stage/gates.sh"
cp -a migrations "$stage/migrations"
cp lab/pool-args.sh lab/m6-pools.env lab/m7-network.env "$stage/"

guest_log="$(mktemp)"
guest_status=1
inventory=""
gates_env="GATES=${GATES:-}"
if [[ -d "$lab" ]] && (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m6: lab VM is running; guest gates ${GATES:-all}"
  set +e
  tar -C "$stage" -czf - . | (cd "$lab" && vagrant ssh -c "rm -rf /tmp/aic-m6 && mkdir -p /tmp/aic-m6 && tar xzf - -C /tmp/aic-m6 && cd /tmp/aic-m6 && sudo env ${gates_env} ./gates.sh") | tee "$guest_log"
  guest_status="${PIPESTATUS[1]}"
  set -e
  inventory="$(cd "$lab" && vagrant ssh -c 'sudo /vagrant/lab/inventory.sh' || true)"
else
  echo "m6: lab VM is not running; guest gates were not run" | tee "$guest_log"
fi

commit="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
dirty="$(git status --porcelain 2>/dev/null || true)"
if [[ "$guest_status" -eq 0 ]]; then
  result="pass"
else
  result="fail"
fi
worktree="clean"
if [[ -n "$dirty" ]]; then
  worktree="dirty"
fi
required=(
  "PASS VG-07 workload cgroup parent is the project slice"
  "PASS VG-07 sidecar cgroup parent is platform-control.slice"
  "PASS VG-07 project slice exists"
  "PASS VG-07 workload cgroup is under the project slice"
  "PASS VG-07 wrong parent fails verification and keeps the charge"
  "PASS VG-07 missing controller fails verification and keeps the charge"
  "PASS VG-08 memory, pid, and swap limits match the reservation"
  "PASS VG-08 cpu.max matches the reserved 200 millis"
  "PASS VG-08 job cancel finished"
  "PASS VG-08 sidecar is still running after cancel"
  "PASS VG-08 fork bomb cancel finished"
  "PASS VG-08 launcher attach failure stopped the workload"
  "PASS VG-08 sidecar is still running after the launcher fallback"
  "PASS VG-08 desired state stays RUNNING after the launcher fallback"
  "PASS VG-08 control slice still answers while the workload burns"
  "PASS VG-08 project slice ceiling bounds two environments"
  "PASS VG-08 failed recreate left both generations charged"
  "PASS VG-09 resources received different projids"
  "PASS VG-09 filling the byte quota failed the write"
  "PASS VG-09 the other resource stayed writable"
  "PASS VG-09 the storage reservation survives environment stop"
  "PASS VG-09 the storage reservation survives environment start"
  "PASS VG-09 filling the inode quota failed the write"
  "PASS VG-09 the other resource stayed writable after the inode write"
  "PASS VG-09 xfs report matches the charged quota"
  "PASS VG-09 purge released the charge and did not reuse the projid"
  "PASS VG-09 purge cleared the xfs charge"
  "PASS VG-10 critical pressure holds a new start"
  "PASS VG-10 critical pressure rejects a new job"
  "PASS VG-10 cancel finished during critical pressure"
  "PASS VG-10 storage delete finished during critical pressure"
  "PASS VG-10 fork bomb cancel finished during critical pressure"
  "PASS VG-10 storage payload checksum is unchanged"
  "PASS VG-10 git object checksum is unchanged"
  "PASS VG-11 an idle environment keeps its reserved memory"
  "PASS VG-11 the stored request quantity matches the caller"
  "PASS VG-11 the third 2 GiB environment waits"
  "PASS VG-11 two 2 GiB allocations are charged"
  "PASS VG-11 one of two last-unit starts is charged"
  "PASS VG-11 the other last-unit start waits"
  "PASS VG-11 a cpu request above the 1/1 pool is unschedulable"
  "PASS VG-11 a cpu sum above the 1/1 pool is not admitted"
  "PASS VG-12 the allocation crash kept a single charged generation"
  "PASS VG-12 after_slice_ensure kept a single charged generation"
  "PASS VG-12 after_cgroup_verify_before_active kept a single charged generation"
  "PASS VG-12 after_release_intent_before_remove kept the charge"
  "PASS VG-12 after_absence_verify_before_released reached released from observation"
  "PASS VG-12 after_quota_set_before_ready kept the storage charge"
  "PASS VG-12 an older generation release left the newer charge"
  "PASS VG-13 weight 2 is admitted before the earlier weight 1 head"
  "PASS VG-13 zero charge admits the earlier head"
  "PASS VG-13 restart preserved the waiting head and the charge"
  "PASS VG-13 a head that does not fit stays the head"
  "PASS VG-13 the large request is still waiting"
  "PASS VG-14 a short burn does not pause a start"
  "PASS VG-14 cleanup finished during pressured"
  "PASS VG-14 sustained CPU pressure pauses a start"
  "PASS VG-14 cleanup finished during critical"
  "PASS VG-14 a start during recovery still waits"
  "PASS VG-14 a start after recovery is admitted"
  "PASS VG-14 a shrunk pool is marked overallocated"
  "PASS VG-14 shrinking the pool left the charge unchanged"
  "PASS VG-14 an increase is rejected while the pool is overallocated"
)
missing=""
if [[ -z "${GATES:-}" ]]; then
  for line in "${required[@]}"; do
    if ! grep -F -q "$line" "$guest_log"; then
      missing="${missing} ${line#PASS }"
    fi
  done
fi
close_note="M6 stays open until this file records a pass for VG-07, VG-08, VG-09, VG-10, VG-11, VG-12, VG-13, and VG-14."
if [[ "$result" == "pass" && -z "$dirty" && -z "${GATES:-}" && -z "$missing" ]]; then
  close_note="This run closes M6."
else
  if [[ -n "$dirty" ]]; then
    result="${result}. The worktree is dirty, so this run does not close the milestone"
  elif [[ -n "${GATES:-}" || -n "$missing" || "$result" != "pass" ]]; then
    result="${result}. This run does not close the milestone"
  fi
fi
stamp="$(date -u +%Y-%m-%d)"
out="docs/qualification/m6-${stamp}.md"
mkdir -p docs/qualification
cat > "$out" <<EOF
# M6 qualification ${stamp}

Result: ${result}

${close_note}

- Commit: ${commit}
- Worktree: ${worktree}
- Go: $(go version)
- Filesystem: the guest gates use /var/lib/aic, which the lab provisions as XFS with project quotas

Guest:

\`\`\`
${inventory:-not collected}
\`\`\`

Guest log:

\`\`\`
$(cat "$guest_log")
\`\`\`

## Storage paths this run does not cover

- Container writable layer
- Docker images
- Container logs
- Temporary files and staging
- Platform metadata on a shared filesystem
EOF

echo "m6: wrote $out ($result)"
exit "$guest_status"
