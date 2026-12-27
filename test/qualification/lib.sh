# shellcheck shell=bash
# Shared lab configuration for the qualification suites. Source this file.
# It sets LAB_ARGS, the aicd flags every suite passes, so that all results come
# from one configuration. pool-args.sh, m6-pools.env, m7-network.env, and aic-fw
# sit next to this file.
lab_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ "$(hostname)" != "aic-lab" ]]; then
  echo "FAIL this suite changes firewall rules and runs only on the lab VM"
  exit 1
fi
if [[ "$(id -u)" != 0 ]]; then
  echo "FAIL this suite must run as root"
  exit 1
fi

# Storage roots belong on the XFS filesystem with project quotas.
export TMPDIR="${LAB_TMPDIR:-/var/lib/aic/qualification}"
install -d -m 0755 "$TMPDIR"

export AIC_FIREWALL_HELPER="${AIC_FIREWALL_HELPER:-$lab_dir/aic-fw}"
# shellcheck disable=SC1091
source "$lab_dir/pool-args.sh"

lab_remap=none
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  lab_remap=dockremap
fi

lab_run="$(mktemp -d)"
chmod 0755 "$lab_run"
LAB_ARGS=(
  --remap-user "$lab_remap"
  --project-uid-base 1 --project-gid-base 1 --project-id-count 65534
  "${AIC_POOL_ARGS[@]}"
  --gateway-socket "$lab_run/gateway.sock"
)

# FR-43 refuses a loopback or private clone host. This documentation-range
# address lives only on the VM's lo and stands in for a public git server.
lab_git_host=203.0.113.10
ip addr replace "$lab_git_host/32" dev lo

# lab_clear_scratch deletes the scratch files of earlier suites. A new database
# hands out XFS project ids from the start again, so old files would be charged
# to the new resources. Call it before a suite, so a failed run can be inspected.
lab_clear_scratch() {
  rm -rf "$TMPDIR"/tmp.*
}

# lab_ensure_probe_cgroup creates the empty lab probe cgroup. nftables refuses
# a socket cgroupv2 match whose path is absent, even when aicd itself is not
# in that cgroup.
lab_ensure_probe_cgroup() {
  if [[ -n "${PROBE_LEVEL:-}" && "${PROBE_LEVEL}" != 0 && -n "${PROBE_CGROUP:-}" ]]; then
    mkdir -p "/sys/fs/cgroup${PROBE_CGROUP}"
  fi
}

# lab_reset removes what an earlier suite left on this VM. It touches only
# platform-labelled containers, managed bridges, and platform-owned tables.
lab_reset() {
  lab_ensure_probe_cgroup
  systemctl disable --now aicd.service aic-gateway.service >/dev/null 2>&1 || true
  pkill -9 -x aicd 2>/dev/null || true
  pkill -9 -x aic-gateway 2>/dev/null || true
  docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker ps -aq --filter label=aic.spike | xargs -r docker rm -f >/dev/null 2>&1 || true
  local id
  for id in $(docker network ls -q); do
    if docker network inspect "$id" --format '{{index .Options "com.docker.network.bridge.name"}}' 2>/dev/null | grep -q "^${FW_BRIDGE_PREFIX}"; then
      docker network rm "$id" >/dev/null 2>&1 || true
    fi
  done
  nft delete table inet "$FW_INET_TABLE" 2>/dev/null || true
  nft delete table bridge "$FW_BRIDGE_TABLE" 2>/dev/null || true
  nft delete table inet "$FW_QUARANTINE_INET_TABLE" 2>/dev/null || true
  nft delete table bridge "$FW_QUARANTINE_BRIDGE_TABLE" 2>/dev/null || true
}
