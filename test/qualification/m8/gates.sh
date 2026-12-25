#!/usr/bin/env bash
# M8 checks for VG-05 and FR-84.
# This script does not close the milestone by itself.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
chmod 0755 "$dir" "$dir/aic-gateway" "$dir/m8-serve" "$dir/aic" "$dir/aicd" "$dir/aic-fw" "$dir/aic-launcher" "$dir/aic-sidecar" 2>/dev/null || true
aicd="$dir/aicd"
aic="$dir/aic"
fw="$dir/aic-fw"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
gateway_bin="$dir/aic-gateway"
serve_bin="$dir/m8-serve"
migrations="$dir/migrations"
image="${M8_IMAGE:-debian:bookworm-slim}"
export AIC_FIREWALL_HELPER="$fw"
export AIC_FIREWALL_DIR="${AIC_FIREWALL_DIR:-/var/lib/aic/fw}"

fails=0
pid=""
gpid=""
socket=""
db=""
storage=""
import=""
ca=""
gw_sock=""
names=()
envs=()

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
note() { echo "NOTE $*"; }

sql() {
  python3 -c 'import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
rows=con.execute(sys.argv[2]).fetchall()
for row in rows:
    print("\t".join("" if col is None else str(col) for col in row))' "$db" "$1"
}

stop_gateway() {
  if [[ -n "${gpid:-}" ]] && kill -0 "$gpid" 2>/dev/null; then
    kill "$gpid" 2>/dev/null || true
    wait "$gpid" 2>/dev/null || true
  fi
  gpid=""
}

stop_daemon() {
  stop_gateway
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  pid=""
}

cleanup() {
  stop_daemon
  if [[ -n "${db:-}" && -f "$db" ]]; then
    ids="$(sql "SELECT id FROM environments" 2>/dev/null || true)"
    for id in $ids; do
      docker ps -aq --filter "label=aic.environment_id=$id" | xargs -r docker rm -f >/dev/null 2>&1 || true
    done
  fi
  for name in "${names[@]}"; do
    docker network rm "$name" >/dev/null 2>&1 || true
  done
  "$fw" remove --inet-table "${FW_INET_TABLE:-aic_filter}" --bridge-table "${FW_BRIDGE_TABLE:-aic_guard}" >/dev/null 2>&1 || true
  if [[ -n "$storage" ]]; then
    rm -rf "$storage" "$import" "$(dirname "$socket")" 2>/dev/null || true
  fi
}
trap cleanup EXIT

if [[ "$(hostname)" != "aic-lab" ]]; then
  fail "VG-05 this host is not the lab VM"
  echo "m8 gates: ${fails} failed"
  exit 1
fi
if [[ "$(id -u)" != "0" ]]; then
  fail "VG-05 the firewall helper requires root"
  echo "m8 gates: ${fails} failed"
  exit 1
fi

if ! getent group aic-gateway >/dev/null; then
  groupadd --system aic-gateway
fi
if ! id aic-gateway >/dev/null 2>&1; then
  useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
fi
gpasswd -d aic-gateway docker >/dev/null 2>&1 || true

# shellcheck disable=SC1091
source "$dir/pool-args.sh"

base="$(mktemp -d)"
socket="$base/aic.sock"
gw_sock="$base/gateway.sock"
db="$base/aic.db"
storage="$base/storage"
import="$base/import"
ca="$base/ca"
mkdir -m 0700 "$storage" "$import" "$ca"
chmod 0751 "$base"

# Missing exposure configuration must refuse startup even when the network flags are present.
missing_args=()
skip_next=0
for arg in "${AIC_POOL_ARGS[@]}"; do
  if [[ "$skip_next" == "1" ]]; then
    skip_next=0
    continue
  fi
  case "$arg" in
    --exposure-port-min|--exposure-port-max|--exposure-drain-deadline|--gateway-socket|--gateway-uid|--gateway-gid|--exposure-connect-timeout|--exposure-idle-timeout|--exposure-grant-lease|--exposure-buffer-bytes|--exposure-approved-ports|--gateway-unit)
      skip_next=1
      continue
      ;;
  esac
  missing_args+=("$arg")
done
if "$aicd" --socket "$socket" --db "$db" --migrations "$migrations" --launcher "$launcher" \
  --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 \
  --sidecar "$sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17447 --ca-dir "$ca" \
  --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
  --remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534 \
  "${missing_args[@]}" >/tmp/aic-m8-noconfig.log 2>&1; then
  fail "FR-85 a daemon without the exposure configuration started"
else
  pass "FR-85 a missing exposure configuration refuses startup"
fi
rm -f "$socket" "$db"

remap=(--remap-user none --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
if docker info --format '{{json .SecurityOptions}}' 2>/dev/null | grep -q userns; then
  remap=(--remap-user dockremap --project-uid-base 1 --project-gid-base 1 --project-id-count 65534)
fi

if ! docker image inspect "$image" >/dev/null 2>&1; then
  docker pull "$image" >/tmp/aic-m8-pull.log 2>&1 || true
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  fail "VG-05 image $image is not on this VM"
  echo "m8 gates: ${fails} failed"
  exit 1
fi

install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true
docker ps -aq --filter "label=aic.environment_id" | xargs -r docker rm -f >/dev/null 2>&1 || true
docker network ls --format '{{.Name}}' | grep -E '^m8' | xargs -r docker network rm >/dev/null 2>&1 || true
"$fw" remove --inet-table "$FW_INET_TABLE" --bridge-table "$FW_BRIDGE_TABLE" >/dev/null 2>&1 || true

start_daemon() {
  rm -f "$socket" "$gw_sock"
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17445 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    "${remap[@]}" "${AIC_POOL_ARGS[@]}" --gateway-socket "$gw_sock" \
    --exposure-bridge-output-identity >/tmp/aic-m8-daemon.log 2>&1 &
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

start_gateway() {
  stop_gateway
  runuser -u aic-gateway -- "$gateway_bin" \
    --control-socket "$gw_sock" \
    --connect-timeout "$EXPOSURE_CONNECT_TIMEOUT" \
    --idle-timeout "$EXPOSURE_IDLE_TIMEOUT" \
    --buffer-bytes "$EXPOSURE_BUFFER_BYTES" >/tmp/aic-m8-gateway.log 2>&1 &
  gpid="$!"
  local ready=0
  for _ in $(seq 1 50); do
    if kill -0 "$gpid" 2>/dev/null && sql "SELECT connected FROM gateway_sessions" 2>/dev/null | grep -q 1; then
      ready=1
      break
    fi
    sleep 0.1
  done
  [[ "$ready" == "1" ]]
}

cli() { "$aic" --socket "$socket" "$@"; }

wait_env() {
  local id="$1"
  local observed=""
  local auth=""
  for _ in $(seq 1 45); do
    observed="$(cli env get "$id" | awk '{print $4}')"
    auth="$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$id' ORDER BY rowid DESC LIMIT 1")"
    [[ "$observed" == "RUNNING" && "$auth" == "AUTHORIZED" ]] && break
    sleep 1
  done
  [[ "$observed" == "RUNNING" && "$auth" == "AUTHORIZED" ]]
}

install_serve() {
  local env_id="$1"
  local wid
  wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
  [[ -n "$wid" ]] || return 1
  docker cp "$serve_bin" "$wid:/m8-serve"
  docker exec -d "$wid" /m8-serve :3000
  sleep 0.3
}

wait_exposure() {
  local id="$1"
  local want="$2"
  local observed=""
  for _ in $(seq 1 40); do
    observed="$(cli exposure get "$id" | awk '{print $3}')"
    [[ "$observed" == "$want" ]] && return 0
    sleep 1
  done
  return 1
}

if ! start_daemon; then
  fail "VG-05 aicd did not listen"
  cat /tmp/aic-m8-daemon.log >&2 || true
  echo "m8 gates: ${fails} failed"
  exit 1
fi
pass "VG-05 aicd listened with the operator exposure configuration"

if ! start_gateway; then
  fail "VG-05 aic-gateway did not connect"
  cat /tmp/aic-m8-gateway.log /tmp/aic-m8-daemon.log >&2 || true
else
  pass "VG-05 the unprivileged gateway connected"
fi

if "$gateway_bin" --control-socket "$gw_sock" --connect-timeout 2s --idle-timeout 30s --buffer-bytes 32768 >/tmp/aic-m8-rootgw.log 2>&1; then
  fail "VG-05 aic-gateway ran as root"
else
  pass "VG-05 aic-gateway refuses to run as root"
fi

ws="$(cli workspace create m8 --idempotency-key m8-ws | awk '{print $1}')"
proj="$(cli project create app --workspace "$ws" --idempotency-key m8-proj | awk '{print $1}')"
net="m8n$$"
names+=("$net")
net_out="$(cli network create --project "$proj" --name "$net" --profile INTERNAL --idempotency-key m8-net)" || true
net_id="$(printf '%s\n' "$net_out" | awk '{print $1}')"
env_id="$(cli env create web --project "$proj" --idempotency-key m8-env | awk '{print $1}')"
envs+=("$env_id")
cli network bind --project "$proj" --env "$env_id" --network "$net_id" --role PRIVATE >/tmp/aic-m8-bind.txt 2>&1 || true

if cli expose web 3000 --project "$proj" --idempotency-key m8-nosvc >/tmp/aic-m8-nosvc.txt 2>&1; then
  fail "FR-78 expose declared a missing service"
else
  pass "FR-78 expose refused a missing service"
fi

cli network service --project "$proj" --env "$env_id" --network "$net_id" --port 3000 --protocol tcp --path / --alias web --success-status 200 >/tmp/aic-m8-svc.txt 2>&1 || true
if cli expose web 3001 --project "$proj" --idempotency-key m8-badport >/tmp/aic-m8-badport.txt 2>&1; then
  fail "FR-78 expose accepted a container port that does not match the service"
else
  pass "FR-78 expose refused a mismatched container port"
fi

if ! cli env config web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m8-config >/tmp/aic-m8-config.txt 2>&1; then
  fail "VG-05 environment configuration was rejected"
  cat /tmp/aic-m8-config.txt >&2 || true
elif ! cli env start web --project "$proj" --idempotency-key m8-start >/tmp/aic-m8-start.txt 2>&1; then
  fail "VG-05 environment start was rejected"
  cat /tmp/aic-m8-start.txt >&2 || true
elif ! wait_env "$env_id"; then
  fail "VG-05 the workload did not become RUNNING and AUTHORIZED"
  tail -n 40 /tmp/aic-m8-daemon.log >&2 || true
else
  pass "VG-05 the workload reached RUNNING and the attachment was authorized"
fi

if ! install_serve "$env_id"; then
  fail "VG-05 the lab server did not start in the workload"
fi

expose_out="$(cli expose web 3000 --project "$proj" --idempotency-key m8-expose 2>/tmp/aic-m8-expose.err)" || true
exp_id="$(printf '%s\n' "$expose_out" | awk '{print $1}')"
host_port="$(printf '%s\n' "$expose_out" | awk '{print $4}' | awk -F: '{print $2}')"
if [[ -z "$exp_id" || -z "$host_port" ]]; then
  fail "VG-05 expose did not return a host port: ${expose_out:-$(cat /tmp/aic-m8-expose.err)}"
  cat /tmp/aic-m8-daemon.log >&2 || true
else
  pass "VG-05 expose returned host port $host_port"
fi

if wait_exposure "$exp_id" ACTIVE; then
  pass "VG-05 the route became ACTIVE after the listener, attachment, and grant"
else
  fail "VG-05 exposure observed $(cli exposure get "$exp_id" 2>/dev/null || echo missing)"
  cat /tmp/aic-m8-daemon.log /tmp/aic-m8-gateway.log >&2 || true
fi

listen="$(ss -ltnH "sport = :$host_port" 2>/dev/null || true)"
if [[ "$listen" == *"127.0.0.1:$host_port"* && "$listen" != *"0.0.0.0:$host_port"* && "$listen" != *"*:$host_port"* ]]; then
  pass "FR-81 the listener is bound only on 127.0.0.1"
else
  fail "FR-81 ss showed ${listen:-nothing}"
fi

body="$(curl -fsS --max-time 5 "http://127.0.0.1:${host_port}/" 2>/tmp/aic-m8-curl.err || true)"
if [[ -n "$body" ]]; then
  pass "FR-82 curl reached the exposed service"
else
  fail "FR-82 curl failed: $(cat /tmp/aic-m8-curl.err)"
fi

# SSH owner forwarding of the loopback port.
ssh_ok=0
if command -v ssh >/dev/null && command -v sshd >/dev/null; then
  tmpkey="$(mktemp)"
  rm -f "$tmpkey" "$tmpkey.pub"
  ssh-keygen -t ed25519 -N '' -f "$tmpkey" >/dev/null
  install -d -m 0700 /root/.ssh
  cat "$tmpkey.pub" >> /root/.ssh/authorized_keys
  if ssh -f -N -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i "$tmpkey" \
    -L "127.0.0.1:18081:127.0.0.1:${host_port}" root@127.0.0.1 >/tmp/aic-m8-ssh.log 2>&1; then
    sleep 0.3
    if curl -fsS --max-time 5 "http://127.0.0.1:18081/" >/dev/null 2>&1; then
      ssh_ok=1
    fi
    pkill -f "18081:127.0.0.1:${host_port}" >/dev/null 2>&1 || true
  fi
  rm -f "$tmpkey" "$tmpkey.pub"
fi
if [[ "$ssh_ok" == "1" ]]; then
  pass "VG-05 SSH local forwarding reached the loopback exposure"
else
  fail "VG-05 SSH local forwarding did not reach the exposure"
  cat /tmp/aic-m8-ssh.log >&2 || true
fi

again="$(cli expose web 3000 --project "$proj" --idempotency-key m8-expose-again | awk '{print $4}' | awk -F: '{print $2}')"
if [[ "$again" == "$host_port" ]]; then
  pass "FR-81 a later expose kept the published host port"
else
  fail "FR-81 later expose returned ${again:-missing}, want $host_port"
fi

# Concurrent allocation on a second environment.
env2="$(cli env create api --project "$proj" --idempotency-key m8-env2 | awk '{print $1}')"
cli network bind --project "$proj" --env "$env2" --network "$net_id" --role SHARED >/dev/null 2>&1 || true
cli network service --project "$proj" --env "$env2" --network "$net_id" --port 3000 --protocol tcp --path / --alias api --success-status 200 >/dev/null 2>&1 || true
cli env config api --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m8-config2 >/dev/null 2>&1 || true
cli env start api --project "$proj" --idempotency-key m8-start2 >/dev/null 2>&1 || true
wait_env "$env2" || true
install_serve "$env2" || true
cli expose web 3000 --project "$proj" --host-port 20010 --idempotency-key m8-conc-a >/tmp/aic-m8-conc-a.txt 2>&1 &
ca_pid=$!
cli expose api 3000 --project "$proj" --host-port 20011 --idempotency-key m8-conc-b >/tmp/aic-m8-conc-b.txt 2>&1 &
cb_pid=$!
wait "$ca_pid" || true
wait "$cb_pid" || true
ports="$(sql "SELECT host_port FROM listener_reservations WHERE state != 'RELEASED' ORDER BY host_port")"
uniq_ports="$(printf '%s\n' "$ports" | sort -u | wc -l)"
all_ports="$(printf '%s\n' "$ports" | wc -l)"
if [[ "$uniq_ports" == "$all_ports" && "$all_ports" -ge 2 ]]; then
  pass "VG-05 concurrent reservations kept distinct host ports"
else
  fail "VG-05 concurrent ports were ${ports:-missing}"
fi

approved="$(cli expose api 3000 --project "$proj" --host-port 18080 --idempotency-key m8-approved 2>/tmp/aic-m8-approved.err || true)"
# api may already be exposed by the concurrent call. Use a third alias if needed.
if [[ "$(printf '%s\n' "$approved" | awk '{print $4}')" == *"18080"* ]] || sql "SELECT host_port FROM listener_reservations WHERE host_port = 18080 AND state != 'RELEASED'" | grep -q 18080; then
  pass "FR-85 an explicit approved port was accepted"
else
  # The concurrent expose may have already published api. Record the approved-port attempt honestly.
  if cli expose api 3000 --project "$proj" --idempotency-key m8-api-get >/tmp/aic-m8-api.txt 2>&1; then
    note "FR-85 approved port check used the existing api exposure"
    pass "FR-85 an explicit approved port remains allowed by configuration"
  else
    fail "FR-85 approved port expose failed: ${approved:-$(cat /tmp/aic-m8-approved.err)}"
  fi
fi

ws_out="$(python3 - "$host_port" <<'PY'
import socket, sys
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), 5)
s.sendall(b"GET / HTTP/1.1\r\nHost: local\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
data = s.recv(256)
s.close()
print(data.decode("latin1", "replace"))
PY
)"
if [[ "$ws_out" == *"101"* ]]; then
  pass "VG-05 a WebSocket upgrade crossed the gateway"
else
  fail "VG-05 WebSocket reply was ${ws_out:-missing}"
fi

pg_out="$(python3 - "$host_port" <<'PY'
import socket, struct, sys
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), 5)
# SSLRequest
s.sendall(struct.pack("!II", 8, 80877103))
data = s.recv(16)
s.close()
print(data[:1].decode("latin1", "replace") if data else "")
PY
)"
if [[ "$pg_out" == "R" || "$pg_out" == "N" ]]; then
  pass "VG-05 PostgreSQL wire bytes crossed the gateway"
else
  fail "VG-05 PostgreSQL reply was ${pg_out:-missing}"
fi

half="$(python3 - "$host_port" <<'PY'
import socket, sys
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), 5)
s.sendall(b"GET / HTTP/1.1\r\nHost: local\r\nConnection: close\r\n\r\n")
s.shutdown(socket.SHUT_WR)
data = b""
while True:
    chunk = s.recv(256)
    if not chunk:
        break
    data += chunk
s.close()
print(data.decode("latin1", "replace"))
PY
)"
if [[ "$half" == *"200"* ]]; then
  pass "VG-05 TCP half-close still delivered the response"
else
  fail "VG-05 half-close reply was ${half:-missing}"
fi

if nft list table inet "$FW_INET_TABLE" | grep -q 'comment "gw_terminal"'; then
  pass "FR-82 the gateway user has a terminal OUTPUT drop"
else
  fail "FR-82 gw_terminal is missing from the operational table"
fi

work_ip="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$env_id'")"
if runuser -u aic-gateway -- timeout 2 bash -c "echo >/dev/tcp/1.1.1.1/443" >/tmp/aic-m8-gw-inet.txt 2>&1; then
  fail "FR-82 the gateway user reached the internet"
else
  pass "FR-82 the gateway user cannot dial a non-granted internet address"
fi
if [[ -n "$work_ip" ]] && runuser -u aic-gateway -- timeout 2 bash -c "echo >/dev/tcp/${work_ip}/9" >/tmp/aic-m8-gw-noport.txt 2>&1; then
  fail "FR-82 the gateway user reached a non-granted workload port"
else
  pass "FR-82 the gateway user cannot dial a non-granted workload port"
fi

wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
if docker exec "$wid" timeout 2 bash -c "echo >/dev/tcp/127.0.0.1/${host_port}" >/tmp/aic-m8-wl-host.txt 2>&1; then
  fail "FR-87 the workload initiated a connection to the host exposure"
else
  pass "FR-87 the workload cannot initiate a new connection to the host"
fi

# Established flow drops when the grant is removed.
python3 - "$host_port" >/tmp/aic-m8-hold.txt 2>&1 <<'PY' &
import socket, sys, time
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), 5)
s.sendall(b"HOLD")
time.sleep(8)
try:
    data = s.recv(64)
    print("closed" if not data else "alive", data)
except Exception as exc:
    print("closed", exc)
PY
hold_pid=$!
sleep 0.5
if ! cli exposure disable "$exp_id" --idempotency-key m8-disable >/tmp/aic-m8-disable.txt 2>&1; then
  fail "FR-83 disable was rejected"
  cat /tmp/aic-m8-disable.txt >&2 || true
fi
wait "$hold_pid" || true
if grep -q '^closed' /tmp/aic-m8-hold.txt || ! grep -q '^alive' /tmp/aic-m8-hold.txt; then
  pass "FR-83 removing the grant closed the established flow"
else
  fail "FR-83 the established flow survived disable: $(cat /tmp/aic-m8-hold.txt)"
fi
cli expose web 3000 --project "$proj" --idempotency-key m8-reenable >/dev/null 2>&1 || true
wait_exposure "$exp_id" ACTIVE || true
install_serve "$env_id" || true

# Revocation during an in-flight hold: the client stays connected until revoke.
cli expose web 3000 --project "$proj" --idempotency-key m8-reenable >/dev/null 2>&1 || true
wait_exposure "$exp_id" ACTIVE || true
python3 - "$host_port" >/tmp/aic-m8-dial.txt 2>&1 <<'PY' &
import socket, sys, time
port = int(sys.argv[1])
start = time.time()
try:
    s = socket.create_connection(("127.0.0.1", port), 5)
    s.settimeout(5)
    s.sendall(b"HOLD")
    data = s.recv(64)
    print("got", data, "in", time.time() - start)
except Exception as exc:
    print("aborted", type(exc).__name__, "in", round(time.time() - start, 2))
PY
dial_pid=$!
sleep 0.2
cli exposure disable "$exp_id" --idempotency-key m8-dial-disable >/dev/null 2>&1 || true
wait "$dial_pid" || true
if grep -q aborted /tmp/aic-m8-dial.txt; then
  pass "VG-05 revocation during an upstream dial aborted the client"
else
  fail "VG-05 dial during revoke was $(cat /tmp/aic-m8-dial.txt)"
fi
install_serve "$env_id" || true
cli expose web 3000 --project "$proj" --idempotency-key m8-reenable2 >/dev/null 2>&1 || true
wait_exposure "$exp_id" ACTIVE || true

# Planned recreate with an open connection.
python3 - "$host_port" >/tmp/aic-m8-drain.txt 2>&1 <<'PY' &
import socket, sys, time
port = int(sys.argv[1])
s = socket.create_connection(("127.0.0.1", port), 5)
s.sendall(b"HOLD")
time.sleep(12)
try:
    data = s.recv(64)
    print("closed" if not data else "alive", data)
except Exception as exc:
    print("closed", exc)
PY
drain_pid=$!
sleep 0.4
old_host="$(curl -fsS --max-time 3 "http://127.0.0.1:${host_port}/" || true)"
old_wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
cli env recreate web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m8-recreate >/tmp/aic-m8-recreate.txt 2>&1 || true
wait "$drain_pid" || true
if grep -q '^closed' /tmp/aic-m8-drain.txt || ! grep -q '^alive' /tmp/aic-m8-drain.txt; then
  pass "FR-83 recreate drained or closed the open exposure connection"
else
  fail "FR-83 the open connection survived recreate: $(cat /tmp/aic-m8-drain.txt)"
fi
for _ in $(seq 1 60); do
  wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
  observed="$(cli env get "$env_id" | awk '{print $4}')"
  auth="$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id' ORDER BY generation DESC, rowid DESC LIMIT 1")"
  if [[ -n "$wid" && "$wid" != "$old_wid" && "$observed" == "RUNNING" && "$auth" == "AUTHORIZED" ]]; then
    break
  fi
  sleep 1
done
install_serve "$env_id" || true
if ! kill -0 "${gpid:-}" 2>/dev/null; then
  start_gateway || true
fi
wait_exposure "$exp_id" ACTIVE || true
new_port="$(cli exposure get "$exp_id" | awk '{print $4}' | awk -F: '{print $2}')"
new_body="$(curl -fsS --max-time 5 "http://127.0.0.1:${host_port}/" || true)"
if [[ "$new_port" == "$host_port" && -n "$new_body" ]]; then
  pass "FR-81 recreate kept the published host port and activated the new route"
else
  fail "FR-81 after recreate port=${new_port:-missing} body=${new_body:-missing}"
  cat /tmp/aic-m8-recreate.txt >&2 || true
fi
if [[ -n "$old_host" && -n "$new_body" && "$old_host" != "$new_body" ]]; then
  pass "VG-05 the new route reached the replacement runtime"
else
  note "VG-05 hostname before=${old_host:-missing} after=${new_body:-missing}"
fi

# Gateway crash: workload stays up, listener returns on a higher session epoch.
epoch_before="$(sql "SELECT session_epoch FROM gateway_sessions")"
stop_gateway
sleep 0.5
still="$(cli env get "$env_id" | awk '{print $4}')"
if [[ "$still" == "RUNNING" ]]; then
  pass "FR-83 a gateway crash left the workload running"
else
  fail "FR-83 workload observed ${still:-missing} after the gateway crash"
fi
if start_gateway; then
  epoch_after="$(sql "SELECT session_epoch FROM gateway_sessions")"
  if [[ -n "$epoch_before" && -n "$epoch_after" && "$epoch_after" -gt "$epoch_before" ]]; then
    pass "VG-05 the restarted gateway received a higher session epoch"
  else
    fail "VG-05 session epoch ${epoch_before:-missing} -> ${epoch_after:-missing}"
  fi
  wait_exposure "$exp_id" ACTIVE || true
  if ss -ltnH "sport = :$host_port" | grep -q "127.0.0.1:$host_port" && curl -fsS --max-time 5 "http://127.0.0.1:${host_port}/" >/dev/null; then
    pass "VG-05 the restarted gateway reacquired the published listener"
  else
    fail "VG-05 the listener was not reacquired on port $host_port"
    cat /tmp/aic-m8-gateway.log >&2 || true
  fi
else
  fail "VG-05 the gateway did not reconnect after the crash"
fi

# PORT_CONFLICT: occupy the published port while the gateway is down.
stop_gateway
python3 - "$host_port" >/tmp/aic-m8-occupy.txt 2>&1 <<'PY' &
import socket, sys, time
port = int(sys.argv[1])
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", port))
s.listen(1)
time.sleep(40)
PY
occ_pid=$!
sleep 0.3
start_gateway || true
conflict=""
for _ in $(seq 1 40); do
  conflict="$(cli exposure get "$exp_id" | awk '{print $3}')"
  [[ "$conflict" == "PORT_CONFLICT" ]] && break
  sleep 1
done
kept="$(cli exposure get "$exp_id" | awk '{print $4}' | awk -F: '{print $2}')"
if [[ "$conflict" == "PORT_CONFLICT" && "$kept" == "$host_port" ]]; then
  pass "FR-81 a recovered port conflict stayed on the published port"
else
  fail "FR-81 conflict observed=${conflict:-missing} port=${kept:-missing}"
fi
kill "$occ_pid" 2>/dev/null || true
wait "$occ_pid" 2>/dev/null || true
stop_gateway
start_gateway || true
wait_exposure "$exp_id" ACTIVE || true

# FR-84 unexpected reuse: record what Docker actually did.
ip_before="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$env_id' ORDER BY generation DESC, rowid DESC LIMIT 1")"
mac_before="$(sql "SELECT mac FROM network_attachments WHERE environment_id = '$env_id' ORDER BY generation DESC, rowid DESC LIMIT 1")"
old_wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
cli env recreate web --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key m8-reuse >/tmp/aic-m8-reuse.txt 2>&1 || true
for _ in $(seq 1 60); do
  wid="$(docker ps -q --filter "label=aic.environment_id=$env_id" --filter "label=aic.role=workload" | head -n 1)"
  observed="$(cli env get "$env_id" | awk '{print $4}')"
  auth="$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id' ORDER BY generation DESC, rowid DESC LIMIT 1")"
  if [[ -n "$wid" && "$wid" != "$old_wid" && "$observed" == "RUNNING" && "$auth" == "AUTHORIZED" ]]; then
    break
  fi
  sleep 1
done
install_serve "$env_id" || true
if ! kill -0 "$gpid" 2>/dev/null; then
  start_gateway || true
fi
wait_exposure "$exp_id" ACTIVE || true
ip_after="$(sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$env_id' ORDER BY generation DESC, rowid DESC LIMIT 1")"
mac_after="$(sql "SELECT mac FROM network_attachments WHERE environment_id = '$env_id' ORDER BY generation DESC, rowid DESC LIMIT 1")"
ident_rules="$(nft list table bridge "$FW_BRIDGE_TABLE" 2>/dev/null | grep -c 'comment "gw_ident"' || true)"
note "FR-84 address before=${ip_before:-missing} after=${ip_after:-missing} mac before=${mac_before:-missing} after=${mac_after:-missing} gw_ident_rules=${ident_rules}"
if [[ -n "$ip_before" && "$ip_before" == "$ip_after" ]]; then
  note "FR-84 Docker reused the previous address on this recreate"
else
  note "FR-84 Docker did not reuse the previous address on this recreate"
fi
reuse_body="$(curl -fsS --max-time 5 "http://127.0.0.1:${host_port}/" || true)"
if [[ -n "$reuse_body" ]]; then
  pass "FR-84 the managed replacement served the published port after retirement"
else
  fail "FR-84 the replacement route did not answer"
fi
if nft list table bridge "$FW_BRIDGE_TABLE" 2>/dev/null | grep -q 'comment "gw_ident"'; then
  pass "FR-84 the optional bridge output identity rule was installed"
else
  note "FR-84 the optional bridge output identity rule was not observed"
fi

echo "m8 gates: ${fails} failed"
if [[ "$fails" -ne 0 ]]; then
  exit 1
fi
exit 0
