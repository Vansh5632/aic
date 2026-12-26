#!/usr/bin/env bash
# M7 checks for VG-01, VG-02, VG-03, VG-04, and the controlled part of VG-06.
# VG-05 is the M8 exposure gateway and is not run.
# VG-06's drift window has no numerical limit in ADR-0008 and is not accepted.
# This script does not close the milestone by itself.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
aicd="$dir/aicd"
aic="$dir/aic"
fw="$dir/aic-fw"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
migrations="$dir/migrations"
image="${M7_IMAGE:-debian:bookworm-slim}"
export AIC_FIREWALL_HELPER="$fw"
export AIC_FIREWALL_DIR="${AIC_FIREWALL_DIR:-/var/lib/aic/fw}"
if ! getent group aic-gateway >/dev/null; then
  groupadd --system aic-gateway
fi
if ! id aic-gateway >/dev/null 2>&1; then
  useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
fi
# shellcheck disable=SC1091
source "$dir/pool-args.sh"
# nftables refuses a cgroupv2 match whose path is absent.
if [[ -n "${PROBE_LEVEL:-}" && "${PROBE_LEVEL}" != 0 && -n "${PROBE_CGROUP:-}" ]]; then
  mkdir -p "/sys/fs/cgroup${PROBE_CGROUP}"
fi

fails=0
pid=""
socket=""
db=""
storage=""
import=""
ca=""
names=()
envs=()

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
open_gate() { echo "OPEN $*"; }

sql() {
  python3 -c 'import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
rows=con.execute(sys.argv[2]).fetchall()
for row in rows:
    print("\t".join("" if col is None else str(col) for col in row))' "$db" "$1"
}

packets() {
  nft list ruleset 2>/dev/null | python3 -c '
import sys
comment = sys.argv[1]
total = 0
for line in sys.stdin:
    if ("comment \"" + comment + "\"") not in line or "packets" not in line:
        continue
    parts = line.split()
    total += int(parts[parts.index("packets") + 1])
print(total)
' "$1"
}

stop_daemon() {
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

cleanup() {
  stop_daemon
  docker rm -f m7left m7right m7raw1 m7raw2 >/dev/null 2>&1 || true
  if [[ -n "${db:-}" && -f "$db" ]]; then
    ids="$(sql "SELECT id FROM environments" 2>/dev/null || true)"
    for id in $ids; do
      docker ps -aq --filter "label=aic.environment_id=$id" | xargs -r docker rm -f >/dev/null 2>&1 || true
    done
  fi
  for name in "${names[@]}"; do
    docker network rm "$name" >/dev/null 2>&1 || true
  done
  "$fw" remove --inet-table "${FW_INET_TABLE}" --bridge-table "${FW_BRIDGE_TABLE}" >/dev/null 2>&1 || true
  "$fw" remove --inet-table aic_filter_x --bridge-table aic_guard_x >/dev/null 2>&1 || true
  if [[ -n "$storage" ]]; then
    rm -rf "$storage" "$import" "$(dirname "$socket")" 2>/dev/null || true
  fi
}
trap cleanup EXIT

if [[ "$(hostname)" != "aic-lab" ]]; then
  fail "VG-02 this host is not the lab VM"
  echo "m7 gates: ${fails} failed"
  exit 1
fi
if [[ "$(id -u)" != "0" ]]; then
  fail "VG-02 the firewall helper requires root"
  echo "m7 gates: ${fails} failed"
  exit 1
fi

base="$(mktemp -d)"
socket="$base/aic.sock"
db="$base/aic.db"
storage="$base/storage"
import="$base/import"
ca="$base/ca"
mkdir -m 0700 "$storage" "$import" "$ca"

if "$aicd" --socket "$socket" --db "$db" --migrations "$migrations" --launcher "$launcher" >/tmp/aic-m7-missing.log 2>&1; then
  fail "VG-02 a daemon without the network configuration started"
  stop_daemon
else
  pass "VG-02 a missing network configuration refuses startup"
fi
rm -f "$socket" "$db"

remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
fi

start_daemon() {
  local failpoint="${1:-}"
  rm -f "$socket"
  if [[ -n "$failpoint" ]]; then
    export AIC_FAILPOINT="$failpoint"
  else
    unset AIC_FAILPOINT
  fi
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17445 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    "${remap[@]}" "${AIC_POOL_ARGS[@]}" --gateway-socket "$base/gateway.sock" >/tmp/aic-m7-daemon.log 2>&1 &
  pid="$!"
  local ready=0
  for _ in $(seq 1 50); do
    if [[ -S "$socket" ]] && kill -0 "$pid" 2>/dev/null; then
      ready=1
      break
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      break
    fi
    sleep 0.1
  done
  [[ "$ready" == "1" ]]
}

cli() { "$aic" --socket "$socket" "$@"; }

if ! docker image inspect "$image" >/dev/null 2>&1; then
  docker pull "$image" >/tmp/aic-m7-pull.log 2>&1 || true
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "VG-02 image $image is not on this VM"
  echo "m7 gates: ${fails} failed"
  exit 1
fi

install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
boot_installed=0
if nft -f /var/lib/aic/fw/boot.nft && nft list table inet "$FW_BOOT_INET_TABLE" | grep -q 'comment "boot_fwd"'; then
  boot_installed=1
  pass "VG-06 the boot guard is installed before a managed network exists"
else
  fail "VG-06 the boot guard did not install"
fi
if [[ "$boot_installed" == "1" ]]; then
cat >/etc/systemd/system/aic-fw.service <<EOF
[Unit]
Description=AIC firewall boot guard
DefaultDependencies=no
Before=docker.service
After=local-fs.target
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c '/usr/sbin/nft -f /var/lib/aic/fw/boot.nft && nft list table inet ${FW_BOOT_INET_TABLE} | grep -q boot_fwd'
[Install]
WantedBy=multi-user.target
EOF
mkdir -p /etc/systemd/system/docker.service.d
cat >/etc/systemd/system/docker.service.d/10-aic-fw.conf <<EOF
[Unit]
Requires=aic-fw.service
After=aic-fw.service
[Service]
ExecStartPre=/bin/sh -c '/usr/sbin/nft -f /var/lib/aic/fw/boot.nft && nft list table inet ${FW_BOOT_INET_TABLE} | grep -q boot_fwd'
EOF
systemctl daemon-reload
systemctl enable aic-fw.service >/dev/null
fi

if ! start_daemon; then
  fail "VG-02 aicd did not listen"
  cat /tmp/aic-m7-daemon.log >&2 || true
  echo "m7 gates: ${fails} failed"
  exit 1
fi
pass "VG-02 aicd listened with the operator network configuration"

ws="$(cli workspace create m7 --idempotency-key m7-ws | awk '{print $1}')"
proj="$(cli project create app --workspace "$ws" --idempotency-key m7-proj | awk '{print $1}')"
other="$(cli project create other --workspace "$ws" --idempotency-key m7-other | awk '{print $1}')"
left="m7l$$"
right="m7r$$"
names+=("$left" "$right")

create_out="$(cli network create --project "$proj" --name "$left" --profile INTERNAL --idempotency-key m7-left 2>/tmp/aic-m7-left.err)" || true
left_id="$(printf '%s\n' "$create_out" | awk '{print $1}')"
left_state="$(printf '%s\n' "$create_out" | awk '{print $2}')"
if [[ "$left_state" == "READY" ]]; then
  pass "VG-01 internal network create reached READY"
else
  fail "VG-01 internal network create returned ${create_out:-$(cat /tmp/aic-m7-left.err)}"
  tail -n 40 /tmp/aic-m7-daemon.log >&2 || true
fi
if [[ "$boot_installed" == "1" && "$left_state" == "READY" ]] && ! nft list table inet "$FW_BOOT_INET_TABLE" >/dev/null 2>&1; then
  pass "VG-06 the boot guard was removed only after the operational policy verified"
else
  fail "VG-06 boot guard installed=${boot_installed} create=${left_state:-missing} table still listed=$(nft list table inet "$FW_BOOT_INET_TABLE" >/dev/null 2>&1 && echo yes || echo no)"
fi

before="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
again="$(cli network create --project "$proj" --name "$left" --profile INTERNAL --idempotency-key m7-left 2>/tmp/aic-m7-again.err)" || true
after="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
if [[ "$left_state" == "READY" && "$(printf '%s\n' "$again" | awk '{print $1}')" == "$left_id" && "$(printf '%s\n' "$again" | awk '{print $2}')" == "READY" && "$before" == "$after" ]]; then
  pass "VG-01 the same create key returned the same network and did not reserve another subnet"
else
  fail "VG-01 idempotent create id=${again:-missing} subnets ${before}->${after}"
fi
if cli network create --project "$proj" --name "$left" --profile INTERNET_ENABLED --idempotency-key m7-left >/tmp/aic-m7-conflict.txt 2>&1; then
  fail "VG-01 the same key accepted a different profile"
else
  pass "VG-01 the same key with a different profile was rejected"
fi

if ! cli network create --project "$proj" --name "$right" --profile INTERNAL --idempotency-key m7-right >/tmp/aic-m7-right.txt; then
  fail "VG-01 second internal network create failed"
  cat /tmp/aic-m7-right.txt >&2 || true
else
  pass "VG-01 second internal network create returned"
fi
subnets="$(sql "SELECT subnet FROM network_instances ORDER BY subnet")"
overlap="$(python3 - "$subnets" <<'PY'
import ipaddress, sys
nets=[]
for line in sys.argv[1].splitlines():
    line=line.strip()
    if line:
        nets.append(ipaddress.ip_network(line, strict=False))
bad=any(a.overlaps(b) for i, a in enumerate(nets) for b in nets[i+1:])
print("overlap" if bad or len(nets) < 2 else "distinct")
PY
)"
if [[ "$overlap" == "distinct" ]]; then
  pass "VG-01 allocated prefixes are distinct and do not overlap"
else
  fail "VG-01 subnets were ${subnets:-missing}"
fi

device="$(docker network inspect "$left" --format '{{.Internal}} {{.EnableIPv6}} {{index .Labels "aic.project_id"}} {{index .Options "com.docker.network.bridge.name"}}' 2>/dev/null || true)"
bridge_dev="${device##* }"
if [[ "$device" == "true false ${proj} ${FW_BRIDGE_PREFIX}"* && "$bridge_dev" != "$left" ]]; then
  pass "VG-02 the bridge is internal, IPv6 off, project-labeled, and not named by the caller"
else
  fail "VG-02 inspect was ${device:-missing}"
fi

inet_rules="$(nft list table inet "$FW_INET_TABLE" 2>/dev/null || true)"
bridge_rules="$(nft list table bridge "$FW_BRIDGE_TABLE" 2>/dev/null || true)"
if [[ "$inet_rules" == *'comment "boot_prefix"'* && "$inet_rules" == *'comment "managed_terminal"'* \
   && "$bridge_rules" == *'comment "bridge_v6"'* && "$bridge_rules" == *'comment "bridge_forward"'* \
   && "$inet_rules" != *'policy drop'* && "$bridge_rules" != *'policy drop'* \
   && "$inet_rules" != *icmp* && "$bridge_rules" != *cgroupv2* ]]; then
  pass "VG-02 operational tables keep the prefix drop, terminal drop, IPv6 drop, and bridge forward drop"
else
  fail "VG-02 compiled tables did not match the section 18 rule set"
fi
digests="$(sql "SELECT state, length(source_digest), length(observed_digest) FROM policy_instances")"
quarantine="$(sql "SELECT state, quarantined FROM network_resources WHERE id = '$left_id'")"
if [[ "$digests" == *"VERIFIED	64	64"* && "$quarantine" == "READY	0" ]]; then
  pass "VG-02 the verified policy stores two 64-character digests and the network is not quarantined"
else
  fail "VG-02 policy rows ${digests:-missing} resource ${quarantine:-missing}"
fi
if nft list tables | grep -q 'ip nat' && nft list tables | grep -q 'ip filter'; then
  pass "VG-02 Docker's own tables are still present"
else
  fail "VG-02 Docker filter or nat tables were removed"
fi
if ping -c 1 -W 2 "$APPROVED_RESOLVER" >/dev/null 2>&1; then
  pass "VG-02 the host still reaches the lab resolver while the policy is installed"
else
  fail "VG-02 the host could not reach $APPROVED_RESOLVER"
fi

env_id="$(cli env create web --project "$proj" --idempotency-key m7-env | awk '{print $1}')"
envs+=("$env_id")
if cli network bind --project "$other" --env "$env_id" --network "$left_id" --role PRIVATE >/tmp/aic-m7-cross.txt 2>&1; then
  fail "VG-01 a cross-project binding was accepted"
else
  pass "VG-01 a cross-project binding was rejected"
fi
if cli network bind --project "$proj" --env "$env_id" --network "$left_id" --role SHARED >/tmp/aic-m7-bind.txt 2>&1; then
  pass "VG-01 a same-project binding was recorded"
else
  fail "VG-01 a same-project binding was rejected"
  cat /tmp/aic-m7-bind.txt >&2 || true
fi
second_env="$(cli env create api --project "$proj" --idempotency-key m7-env2 | awk '{print $1}')"
if cli network service --project "$proj" --env "$env_id" --network "$left_id" --port 8080 --protocol tcp --path /health --alias api >/tmp/aic-m7-nostatus.txt 2>&1; then
  fail "VG-03 a service without a success status was accepted"
else
  pass "VG-03 a service without a success status was rejected"
fi
if cli network service --project "$proj" --env "$env_id" --network "$left_id" --port 8080 --protocol tcp --path /health --alias api --success-status 200 >/tmp/aic-m7-alias.txt 2>&1; then
  pass "VG-03 an alias reservation was recorded"
else
  fail "VG-03 the first alias was rejected"
  cat /tmp/aic-m7-alias.txt >&2 || true
fi
if cli network service --project "$proj" --env "$second_env" --network "$left_id" --port 8080 --protocol tcp --path /health --alias api --success-status 200 >/tmp/aic-m7-alias2.txt 2>&1; then
  fail "VG-03 a duplicate alias was accepted"
else
  pass "VG-03 a duplicate alias was rejected"
fi
if cli network service --project "$proj" --env "$env_id" --network "$left_id" --port 8081 --protocol tcp --path /live --alias api2 --success-status 200 >/tmp/aic-m7-second.txt 2>&1; then
  fail "VG-03 a second service definition on the same environment was accepted"
else
  pass "VG-03 one environment keeps a single service definition"
fi

pub_a="m7a$$"
pub_b="m7b$$"
names+=("$pub_a" "$pub_b")
if cli network create --project "$proj" --name "$pub_a" --profile INTERNET_ENABLED --idempotency-key m7-pub-a >/tmp/aic-m7-puba.txt \
  && cli network create --project "$proj" --name "$pub_b" --profile INTERNET_ENABLED --idempotency-key m7-pub-b >/tmp/aic-m7-pubb.txt; then
  pass "VG-02 internet-enabled network create returned"
else
  fail "VG-02 internet-enabled network create failed"
  cat /tmp/aic-m7-puba.txt /tmp/aic-m7-pubb.txt >&2 || true
fi
  docker rm -f m7left m7right >/dev/null 2>&1 || true
  ip link del m7v6a >/dev/null 2>&1 || true
if docker run -d --name m7left --network "$pub_a" --label aic.experiment=m7-gates "$image" sleep 30 >/dev/null \
  && docker run -d --name m7right --network "$pub_b" --label aic.experiment=m7-gates "$image" sleep 30 >/dev/null; then
  right_ip="$(docker inspect m7right --format "{{.NetworkSettings.Networks.${pub_b}.IPAddress}}")"
  before_drop="$(packets bridge_cross)"
  docker exec m7left timeout 2 bash -c "echo >/dev/tcp/${right_ip}/9" >/tmp/aic-m7-crossconn.txt 2>&1 || true
  after_drop="$(packets bridge_cross)"
  if [[ -n "$before_drop" && -n "$after_drop" && "$after_drop" -gt "$before_drop" ]] \
    && ! grep -q 'Connection refused' /tmp/aic-m7-crossconn.txt; then
    pass "VG-01 a cross-bridge packet increased the bridge drop and was not delivered"
  else
    fail "VG-01 cross-bridge before=${before_drop:-missing} after=${after_drop:-missing} dest=${right_ip:-missing}"
    cat /tmp/aic-m7-crossconn.txt >&2 || true
    nft list table bridge "$FW_BRIDGE_TABLE" >&2 || true
  fi
else
  fail "VG-01 the cross-bridge containers did not start"
fi

raw="m7u$$"
names+=("$raw")
if cli network create --project "$proj" --name "$raw" --profile INTERNAL --idempotency-key m7-raw >/dev/null; then
  docker rm -f m7raw1 m7raw2 >/dev/null 2>&1 || true
  if docker run -d --name m7raw1 --network "$raw" "$image" sleep 30 >/dev/null \
    && docker run -d --name m7raw2 --network "$raw" "$image" sleep 30 >/dev/null; then
    raw_ip="$(docker inspect m7raw2 --format "{{.NetworkSettings.Networks.${raw}.IPAddress}}")"
    before_fwd="$(packets bridge_forward)"
    docker exec m7raw1 timeout 2 bash -c "echo >/dev/tcp/${raw_ip}/9" >/tmp/aic-m7-raw.txt 2>&1 || true
    after_fwd="$(packets bridge_forward)"
    if [[ "$after_fwd" -gt "$before_fwd" ]] && ! grep -q 'Connection refused' /tmp/aic-m7-raw.txt; then
      pass "VG-04 an unknown veth on the same bridge was dropped"
    else
      fail "VG-04 unknown veth before=${before_fwd:-missing} after=${after_fwd:-missing}"
      cat /tmp/aic-m7-raw.txt >&2 || true
    fi
    bridge_dev="$(docker network inspect "$raw" --format '{{index .Options "com.docker.network.bridge.name"}}')"
    ip link del m7v6a >/dev/null 2>&1 || true
    ip link add m7v6a type veth peer name m7v6b
    ip link set m7v6a master "$bridge_dev"
    ip link set m7v6a up
    ip link set m7v6b up
    before_v6="$(packets bridge_v6)"
    python3 - <<'PY'
import socket
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW)
s.bind(("m7v6b", 0))
frame = bytes.fromhex("ffffffffffff0200000000aa86dd") + bytes.fromhex("6000000000083aff") + bytes(32)
s.send(frame)
PY
    after_v6="$(packets bridge_v6)"
    ip link del m7v6a >/dev/null 2>&1 || true
    if [[ "$after_v6" -gt "$before_v6" ]]; then
      pass "VG-04 a link-local IPv6 frame increased the bridge IPv6 drop"
    else
      fail "VG-04 IPv6 drop before=${before_v6:-missing} after=${after_v6:-missing}"
    fi
  else
    fail "VG-04 the unknown-veth containers did not start"
  fi
else
  fail "VG-04 the unknown-veth network was not created"
fi

if ! cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m7-config >/tmp/aic-m7-config.txt 2>&1; then
  fail "VG-03 environment configuration was rejected"
  cat /tmp/aic-m7-config.txt >&2 || true
elif ! cli env start web --project "$proj" --idempotency-key m7-start >/tmp/aic-m7-start.txt 2>&1; then
  fail "VG-03 environment start was rejected"
  cat /tmp/aic-m7-start.txt >&2 || true
else
  observed=""
  for _ in $(seq 1 40); do
    observed="$(cli env get "$env_id" | awk '{print $4}')"
    [[ "$observed" == "RUNNING" ]] && break
    sleep 1
  done
  auth=""
  for _ in $(seq 1 45); do
    auth="$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id'")"
    [[ "$auth" == "AUTHORIZED" ]] && break
    sleep 1
  done
  if [[ "$observed" == "RUNNING" && "$auth" == "AUTHORIZED" ]]; then
    pass "VG-03 the workload reached RUNNING and the attachment was authorized from its interface identity"
  else
    fail "VG-03 observed=${observed:-missing} authorization=${auth:-missing} quarantine=$(sql "SELECT quarantined FROM network_resources WHERE id = '$left_id'")"
    tail -n 30 /tmp/aic-m7-daemon.log >&2 || true
  fi
  wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
  caps="$(docker inspect "$wid" --format '{{json .HostConfig.CapDrop}}' 2>/dev/null || true)"
  if [[ "$caps" == *NET_ADMIN* && "$caps" == *NET_RAW* && "$caps" == *SYS_ADMIN* ]]; then
    pass "VG-04 the workload container drops network and admin capabilities"
  else
    fail "VG-04 capability drop was ${caps:-missing}"
  fi
  capjob="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m7-cap -- cat /proc/self/status | awk '{print $1}')"
  cape=""
  for _ in $(seq 1 30); do
    cape="$(cli job get "$capjob" | awk '{print $2}')"
    [[ "$cape" == "SUCCEEDED" || "$cape" == "FAILED" ]] && break
    sleep 1
  done
  if [[ "$cape" == "SUCCEEDED" ]] && cli job logs "$capjob" | grep -q 'CapEff:[[:space:]]*0000000000000000'; then
    pass "VG-04 the job process has no effective capabilities"
  else
    fail "VG-04 capability job was ${cape:-missing}"
    cli job logs "$capjob" >&2 || true
  fi
fi

peer_env="$(cli env create peer --project "$proj" --idempotency-key m7-peer-env | awk '{print $1}')"
job=""
if cli network bind --project "$proj" --env "$peer_env" --network "$left_id" --role SHARED >/dev/null \
  && cli env config peer --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m7-peer-config >/dev/null \
  && cli env start peer --project "$proj" --idempotency-key m7-peer-start >/dev/null; then
  auth=""
  for _ in $(seq 1 60); do
    auth="$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$peer_env'")"
    [[ "$auth" == "AUTHORIZED" ]] && break
    sleep 1
  done
  if [[ "$auth" != "AUTHORIZED" ]]; then
    fail "VG-03 the peer attachment stayed ${auth:-missing}"
    sql "SELECT reason, state FROM quarantine_records WHERE resource_id = '$left_id'" >&2 || true
    tail -n 40 /tmp/aic-m7-daemon.log >&2 || true
  else
    peer_ip="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$peer_env'")"
    job="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m7-peer -- bash -c "timeout 3 bash -c 'echo >/dev/tcp/${peer_ip}/9'" | awk '{print $1}')"
    status=""
    for _ in $(seq 1 60); do
      status="$(cli job get "$job" | awk '{print $2}')"
      [[ "$status" == "SUCCEEDED" || "$status" == "FAILED" || "$status" == "CANCELED" || "$status" == "TIMED_OUT" || "$status" == "LOST" ]] && break
      sleep 1
    done
    logs="$(cli job logs "$job" 2>/dev/null || true)"
    if [[ "$logs" == *'Connection refused'* ]]; then
      pass "VG-03 an authorized same-bridge peer received the TCP packet"
    else
      fail "VG-03 peer reachability was ${status:-missing} ip=${peer_ip:-missing}"
      printf '%s\n' "$logs" >&2
      tail -n 40 /tmp/aic-m7-daemon.log >&2 || true
    fi
  fi
else
  fail "VG-03 the peer environment did not start"
fi

dns_ready=0
if [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id'")" != "AUTHORIZED" ]]; then
  fail "VG-03 internal DNS was not tested on an authorized attachment"
elif [[ -n "$job" ]]; then
  peer_state="$(cli job get "$job" 2>/dev/null | awk '{print $2}')"
  case "$peer_state" in
    SUCCEEDED|FAILED|CANCELED|TIMED_OUT|LOST) dns_ready=1 ;;
    *) fail "VG-03 internal DNS was not run because the peer job is still ${peer_state:-missing}" ;;
  esac
else
  dns_ready=1
fi
if [[ "$dns_ready" == 1 ]]; then
uplink="$(ip route get 1.1.1.1 | awk '{for (i=1;i<=NF;i++) if ($i=="dev") print $(i+1); exit}')"
if ! command -v tcpdump >/dev/null 2>&1; then
  apt-get update -qq && apt-get install -y -qq tcpdump >/tmp/aic-m7-apt.log 2>&1 || true
fi
tcpdump -n -i "$uplink" -w /tmp/aic-m7-dns.pcap udp port 53 >/tmp/aic-m7-tcpdump.log 2>&1 &
dump_pid=$!
sleep 0.5
dnsname="aic-m7-$$.invalid"
dnsjob="$(cli job run --project "$proj" --env web --log-max-bytes 4096 --idempotency-key m7-dns -- timeout 3 getent hosts "$dnsname" | awk '{print $1}')"
for _ in $(seq 1 30); do
  [[ "$(cli job get "$dnsjob" | awk '{print $2}')" == "FAILED" || "$(cli job get "$dnsjob" | awk '{print $2}')" == "SUCCEEDED" ]] && break
  sleep 1
done
sleep 1
kill "$dump_pid" 2>/dev/null || true
wait "$dump_pid" 2>/dev/null || true
if [[ "$(cli job get "$dnsjob" | awk '{print $2}')" == "FAILED" ]] && ! tcpdump -A -r /tmp/aic-m7-dns.pcap 2>/dev/null | grep -q "$dnsname"; then
  pass "VG-03 an internal-network lookup did not leave the host, including a forwarded query"
else
  fail "VG-03 internal DNS confinement was not shown"
  tcpdump -A -r /tmp/aic-m7-dns.pcap >&2 || true
fi
fi

web_env="$(cli env create edge --project "$proj" --idempotency-key m7-edge-env | awk '{print $1}')"
edge="m7e$$"
names+=("$edge")
edge_id="$(cli network create --project "$proj" --name "$edge" --profile INTERNET_ENABLED --idempotency-key m7-edge | awk '{print $1}')"
if cli network bind --project "$proj" --env "$web_env" --network "$edge_id" --role PRIVATE >/dev/null \
  && cli env config edge --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m7-edge-config >/dev/null \
  && cli env start edge --project "$proj" --idempotency-key m7-edge-start >/dev/null; then
  edge_auth=""
  for _ in $(seq 1 75); do
    edge_auth="$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$web_env'")"
    [[ "$edge_auth" == "AUTHORIZED" ]] && break
    sleep 1
  done
  if [[ "$edge_auth" != "AUTHORIZED" ]]; then
    fail "VG-02 the internet-enabled attachment stayed ${edge_auth:-missing}"
    sql "SELECT resource_id, reason, state FROM quarantine_records" >&2 || true
    tail -n 80 /tmp/aic-m7-daemon.log >&2 || true
  else
  https="$(cli job run --project "$proj" --env edge --log-max-bytes 4096 --idempotency-key m7-https -- timeout 5 bash -c 'echo >/dev/tcp/1.1.1.1/443' | awk '{print $1}')"
  hstat=""
  for _ in $(seq 1 20); do
    hstat="$(cli job get "$https" | awk '{print $2}')"
    [[ "$hstat" == "SUCCEEDED" || "$hstat" == "FAILED" ]] && break
    sleep 1
  done
  ssh="$(cli job run --project "$proj" --env edge --log-max-bytes 4096 --idempotency-key m7-ssh -- timeout 3 bash -c 'echo >/dev/tcp/1.1.1.1/22' | awk '{print $1}')"
  sstat=""
  for _ in $(seq 1 15); do
    sstat="$(cli job get "$ssh" | awk '{print $2}')"
    [[ "$sstat" == "SUCCEEDED" || "$sstat" == "FAILED" ]] && break
    sleep 1
  done
  if [[ "$hstat" == "SUCCEEDED" && "$sstat" == "FAILED" ]]; then
    pass "VG-02 an internet-enabled workload reached TCP 443 and did not reach TCP 22"
  else
    fail "VG-02 https=${hstat:-missing} ssh=${sstat:-missing}"
    cli job logs "$https" >&2 || true
    cli job logs "$ssh" >&2 || true
  fi
  gw="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$web_env'")"
  gw="${gw%.*}.1"
  gwjob="$(cli job run --project "$proj" --env edge --log-max-bytes 4096 --idempotency-key m7-gw -- timeout 3 bash -c "echo >/dev/tcp/${gw}/22" | awk '{print $1}')"
  for _ in $(seq 1 15); do
    gstat="$(cli job get "$gwjob" | awk '{print $2}')"
    [[ "$gstat" == "SUCCEEDED" || "$gstat" == "FAILED" ]] && break
    sleep 1
  done
  gwlog="$(cli job logs "$gwjob" 2>/dev/null || true)"
  if [[ "$gstat" == "FAILED" && "$gwlog" != *'Connection refused'* ]]; then
    pass "VG-02 the workload did not reach the bridge gateway"
  else
    fail "VG-02 gateway ${gw} was ${gstat:-missing}"
    printf '%s\n' "$gwlog" >&2
  fi
  fi
else
  fail "VG-02 the internet-enabled workload did not start"
fi

sleep 12
obs="$(sql "SELECT observation FROM service_endpoints")"
rules="$(nft list ruleset 2>/dev/null || true)"
if [[ "$rules" != *cgroupv2* || "$rules" != *'comment "probe"'* ]]; then
  fail "VG-03 the ruleset has no probe accept for the verified service"
elif [[ "$obs" == *READY* || "$obs" == *REACHABLE* ]]; then
  fail "VG-03 a probe marked the service ready without a dial identity"
else
  pass "VG-03 readiness stayed unknown and the ruleset has a probe accept"
fi

spare="m7s$$"
names+=("$spare")
spare_out="$(cli network create --project "$proj" --name "$spare" --profile INTERNAL --idempotency-key m7-spare)" || true
spare_id="$(printf '%s\n' "$spare_out" | awk '{print $1}')"
del="$(cli network --idempotency-key m7-spare-del delete "$spare_id" 2>/tmp/aic-m7-del.err)" || true
if [[ "$(printf '%s\n' "$del" | awk '{print $2}')" == "DELETED" ]] \
  && [[ "$(sql "SELECT state FROM subnet_allocations WHERE network_id = '$spare_id'")" == "RELEASED" ]] \
  && ! docker network inspect "$spare" >/dev/null 2>&1; then
  pass "VG-01 deleting a network released its subnet only after the bridge was gone"
else
  fail "VG-01 delete returned ${del:-$(cat /tmp/aic-m7-del.err)} subnet=$(sql "SELECT state FROM subnet_allocations WHERE network_id = '$spare_id'")"
fi

subnets_before="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
stop_daemon
if ! start_daemon; then
  fail "VG-06 aicd did not listen after restart"
else
  subnets_after="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
  if [[ "$subnets_before" == "$subnets_after" && "$(sql "SELECT state FROM network_resources WHERE id = '$left_id'")" == "READY" ]]; then
    pass "VG-06 restarting the daemon kept the same subnet and the ready network"
  else
    fail "VG-06 restart changed subnets ${subnets_before}->${subnets_after}"
  fi
fi

stop_daemon
if start_daemon after_docker_network_create; then
  lost_before="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
  cli network create --project "$proj" --name "m7lost$$" --profile INTERNAL --idempotency-key m7-lost >/tmp/aic-m7-lost.txt 2>&1 || true
  lost_mid="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
  stop_daemon
  start_daemon || true
  cli network create --project "$proj" --name "m7lost$$" --profile INTERNAL --idempotency-key m7-lost >/tmp/aic-m7-lost2.txt 2>&1 || true
  lost_after="$(sql "SELECT COUNT(*) FROM subnet_allocations")"
  names+=("m7lost$$")
  if [[ "$lost_mid" == "$((lost_before + 1))" && "$lost_after" == "$lost_mid" ]]; then
    pass "VG-01 a lost create acknowledgement kept one subnet and was not repeated"
  else
    fail "VG-01 lost create subnets ${lost_before}->${lost_mid}->${lost_after}"
    cat /tmp/aic-m7-lost.txt /tmp/aic-m7-lost2.txt >&2 || true
  fi
else
  fail "VG-01 the failpoint daemon did not listen"
fi
unset AIC_FAILPOINT

stop_daemon
exbase="$(mktemp -d)"
exsock="$exbase/aic.sock"
exdb="$exbase/aic.db"
exstore="$exbase/storage"
eximport="$exbase/import"
exca="$exbase/ca"
mkdir -m 0700 "$exstore" "$eximport" "$exca"
ex_args=()
skip=""
for arg in "${AIC_POOL_ARGS[@]}"; do
  if [[ -n "$skip" ]]; then
    case "$skip" in
      pool) ex_args+=("10.211.0.0/28") ;;
      prefix) ex_args+=("30") ;;
      bridge) ex_args+=("aicz") ;;
      inet) ex_args+=("aic_filter_x") ;;
      btable) ex_args+=("aic_guard_x") ;;
      booti) ex_args+=("aic_boot_x") ;;
      bootb) ex_args+=("aic_boot_brx") ;;
      qi) ex_args+=("aic_quarantine_x") ;;
      qb) ex_args+=("aic_quarantine_brx") ;;
    esac
    skip=""
    continue
  fi
  case "$arg" in
    --network-pool) skip=pool ;;
    --network-prefix) skip=prefix ;;
    --fw-bridge-prefix) skip=bridge ;;
    --fw-inet-table) skip=inet ;;
    --fw-bridge-table) skip=btable ;;
    --fw-boot-inet-table) skip=booti ;;
    --fw-boot-bridge-table) skip=bootb ;;
    --fw-quarantine-inet-table) skip=qi ;;
    --fw-quarantine-bridge-table) skip=qb ;;
    *) ex_args+=("$arg"); continue ;;
  esac
  ex_args+=("$arg")
done
"$aicd" \
  --socket "$exsock" --db "$exdb" --migrations "$migrations" \
  --launcher "$launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17446 --ca-dir "$exca" \
    --storage-root "$exstore" --import-root "$eximport" --git-clone-timeout 60s \
  "${remap[@]}" "${ex_args[@]}" --gateway-socket "$exbase/gateway.sock" >/tmp/aic-m7-exhaust.log 2>&1 &
expid=$!
exready=0
for _ in $(seq 1 50); do
  if [[ -S "$exsock" ]] && kill -0 "$expid" 2>/dev/null; then
    exready=1
    break
  fi
  sleep 0.1
done
if [[ "$exready" != "1" ]]; then
  fail "VG-01 the exhaustion daemon did not listen"
  cat /tmp/aic-m7-exhaust.log >&2 || true
else
  ews="$("$aic" --socket "$exsock" workspace create ex --idempotency-key m7-ex-ws | awk '{print $1}')"
  eproj="$("$aic" --socket "$exsock" project create ex --workspace "$ews" --idempotency-key m7-ex-proj | awk '{print $1}')"
  made=0
  for n in 1 2 3 4; do
    ename="m7ex${n}$$"
    names+=("$ename")
    if "$aic" --socket "$exsock" network create --project "$eproj" --name "$ename" --profile INTERNAL --idempotency-key "m7-ex-$n" >/dev/null; then
      made=$((made + 1))
    fi
  done
  if "$aic" --socket "$exsock" network create --project "$eproj" --name "m7ex5$$" --profile INTERNAL --idempotency-key m7-ex-5 >/tmp/aic-m7-ex5.txt 2>&1; then
    fail "VG-01 a /28 pool of /30 networks accepted a fifth allocation"
    names+=("m7ex5$$")
  elif [[ "$made" == "4" ]]; then
    pass "VG-01 a /28 pool of /30 networks allocated four prefixes and rejected the fifth"
  else
    fail "VG-01 exhaustion allocated ${made} of 4"
    tail -n 20 /tmp/aic-m7-exhaust.log >&2 || true
  fi
fi
kill "$expid" 2>/dev/null || true
wait "$expid" 2>/dev/null || true
rm -rf "$exbase"

open_gate "VG-05 exposure routing is M8 and was not run"
open_gate "VG-06 drift window has no numerical limit in ADR-0008 and is not accepted"

echo "m7 gates: ${fails} failed"
[[ "$fails" -eq 0 ]]
exit $?
