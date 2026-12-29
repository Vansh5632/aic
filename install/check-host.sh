#!/usr/bin/env bash
# Host checks reused from the lab scripts, without the lab version pins.
set -euo pipefail

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

if [[ ! -e /sys/fs/cgroup/cgroup.controllers ]]; then
  fail "cgroup v2 is required: /sys/fs/cgroup/cgroup.controllers is missing"
fi

command -v docker >/dev/null || fail "docker is missing"
command -v nft >/dev/null || fail "nft is missing"
command -v iptables >/dev/null || fail "iptables is missing"
command -v xfs_quota >/dev/null || fail "xfs_quota is missing"

docker info --format '{{.ServerVersion}}' >/dev/null || fail "docker did not answer"

driver="$(docker info --format '{{.CgroupDriver}}')"
cgroup_version="$(docker info --format '{{.CgroupVersion}}')"
[[ "$driver" == "systemd" ]] || fail "CgroupDriver ${driver}"
[[ "$cgroup_version" == "2" ]] || fail "Cgroup Version ${cgroup_version}"

iptables --version | grep -q nf_tables || fail "iptables is not using nf_tables: $(iptables --version)"

state_root="${AIC_STATE_ROOT:-/var/lib/aic}"
if [[ -n "${AIC_ROOT:-}" ]]; then
  state_root="${AIC_ROOT}/var/lib/aic"
fi
mount_info="$(findmnt -no FSTYPE,OPTIONS "$state_root")"
[[ "$mount_info" == xfs* ]] || fail "$state_root filesystem: ${mount_info}"
case "$mount_info" in
  *prjquota*|*pquota*) ;;
  *) fail "$state_root is missing prjquota: ${mount_info}" ;;
esac

quota="$(xfs_quota -x -c 'state -p' "$state_root")"
grep -q 'Accounting: ON' <<<"$quota" || fail "project quota accounting is off"
grep -q 'Enforcement: ON' <<<"$quota" || fail "project quota enforcement is off"

echo "PASS host checks"
