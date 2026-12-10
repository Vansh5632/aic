#!/usr/bin/env bash
# Guest checks for M0. Exits non-zero on the first failure.
set -euo pipefail

versions=/vagrant/lab/versions.env
# shellcheck disable=SC1090
source "$versions"
bin=/vagrant/bin

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

server="$(docker info --format '{{.ServerVersion}}')"
[[ "$server" == "$DOCKER_SERVER_VERSION" ]] || fail "docker server ${server}, want ${DOCKER_SERVER_VERSION}"

driver="$(docker info --format '{{.CgroupDriver}}')"
cgroup_version="$(docker info --format '{{.CgroupVersion}}')"
[[ "$driver" == "systemd" ]] || fail "CgroupDriver ${driver}"
[[ "$cgroup_version" == "2" ]] || fail "Cgroup Version ${cgroup_version}"

iptables --version | grep -q nf_tables || fail "iptables is not using nf_tables: $(iptables --version)"

mount_info="$(findmnt -no FSTYPE,OPTIONS /var/lib/aic)"
[[ "$mount_info" == xfs* ]] || fail "/var/lib/aic filesystem: ${mount_info}"
case "$mount_info" in
  *prjquota*|*pquota*) ;;
  *) fail "/var/lib/aic is missing prjquota: ${mount_info}" ;;
esac

quota="$(xfs_quota -x -c 'state -p' /var/lib/aic)"
grep -q 'Accounting: ON' <<<"$quota" || fail "project quota accounting is off"
grep -q 'Enforcement: ON' <<<"$quota" || fail "project quota enforcement is off"

[[ -x "$bin/aic-launcher" ]] || fail "missing $bin/aic-launcher"
alpine_out="$(docker run --rm --entrypoint /aic-launcher \
  -v "$bin/aic-launcher:/aic-launcher:ro" alpine --version)"
distroless_out="$(docker run --rm --entrypoint /aic-launcher \
  -v "$bin/aic-launcher:/aic-launcher:ro" gcr.io/distroless/static --version)"
[[ "$alpine_out" == aic-launcher\ * ]] || fail "alpine launcher output: ${alpine_out}"
[[ "$alpine_out" == "$distroless_out" ]] || fail "distroless launcher output: ${distroless_out}"

[[ -x "$bin/aicd" && -x "$bin/aic" ]] || fail "missing aicd or aic"
# shellcheck disable=SC1091
source /vagrant/lab/pool-args.sh
install -d -m 0750 /run/aic /var/lib/aic/check-storage /var/lib/aic/check-import /var/lib/aic/check-ca
socket=/run/aic/aicd.sock
"$bin/aicd" \
  --socket "$socket" --db /var/lib/aic/check.db --migrations /vagrant/migrations \
  --launcher "$bin/aic-launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 1 --job-gid 1 \
  --sidecar "$bin/aic-sidecar" --sidecar-image alpine \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir /var/lib/aic/check-ca \
  --storage-root /var/lib/aic/check-storage --import-root /var/lib/aic/check-import --git-clone-timeout 60s \
  --remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534 \
  "${AIC_POOL_ARGS[@]}" \
  >/tmp/aicd.log 2>&1 &
pid=$!
cleanup() {
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT

ready=0
for _ in $(seq 1 50); do
  if [[ -S "$socket" ]]; then
    ready=1
    break
  fi
  if ! kill -0 "$pid" 2>/dev/null; then
    cat /tmp/aicd.log >&2 || true
    fail "aicd exited before listening"
  fi
  sleep 0.1
done
[[ "$ready" == 1 ]] || fail "aicd did not create $socket"

version_out="$("$bin/aic" --socket "$socket" version)"
client="$(awk '/^client / { print $2 }' <<<"$version_out")"
daemon="$(awk '/^daemon / { print $2 }' <<<"$version_out")"
[[ -n "$client" && "$client" == "$daemon" ]] || fail "version output: ${version_out}"

echo "PASS docker-version ${server}"
echo "PASS cgroup-driver ${driver}"
echo "PASS cgroup-version ${cgroup_version}"
echo "PASS iptables-nft"
echo "PASS xfs-project-quota"
echo "PASS launcher ${alpine_out}"
echo "PASS version-call"
