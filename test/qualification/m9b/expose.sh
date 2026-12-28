#!/usr/bin/env bash
# VG-05 checks that M8 left open. Lab VM only.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
gpid=""
watch_pid=""
dump_pid=""
wrong_http_pid=""
wrong_name=aic-m9b-wrong-ep
wrong_marker=WRONG-ENDPOINT

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
note() { echo "NOTE $*"; }
check() {
  local name="$1"
  shift
  if "$@"; then pass "$name"; else fail "$name"; fi
}
until_true() {
  local n=$(($1 * 2))
  shift
  while ((n-- > 0)); do
    "$@" && return 0
    sleep 0.5
  done
  return 1
}

base="$(mktemp -d)"
chmod 0751 "$base"
mkdir -m 0700 "$base/storage" "$base/import" "$base/ca"
db="$base/aic.db"
gw_sock="$lab_run/gateway.sock"
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
for row in sqlite3.connect(sys.argv[1], timeout=5).execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))' "$db" "$1"
}

stop_all() {
  [[ -n "$watch_pid" ]] && kill "$watch_pid" 2>/dev/null && wait "$watch_pid" 2>/dev/null
  [[ -n "$dump_pid" ]] && kill "$dump_pid" 2>/dev/null && wait "$dump_pid" 2>/dev/null
  [[ -n "$wrong_http_pid" ]] && kill "$wrong_http_pid" 2>/dev/null && wait "$wrong_http_pid" 2>/dev/null
  docker rm -f "$wrong_name" >/dev/null 2>&1 || true
  [[ -n "$gpid" ]] && kill "$gpid" 2>/dev/null && wait "$gpid" 2>/dev/null
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  watch_pid=""
  dump_pid=""
  wrong_http_pid=""
  gpid=""
  pid=""
}
trap 'stop_all; pkill -9 -x aic-gateway >/dev/null 2>&1 || true; lab_reset' EXIT

host_port_of() {
  awk '{print $4}' <<<"$1" | awk -F: '{print $NF}'
}

install_serve() {
  local env_id="$1" port="$2" wid
  wid="$(workload_id "$env_id")"
  [[ -n "$wid" ]] || return 1
  docker cp "$dir/m8-serve" "$wid:/m8-serve" || return 1
  docker exec -d "$wid" /m8-serve ":$port"
}

workload_id() {
  docker ps -q --no-trunc --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload" | awk 'NF { print; exit }'
}

container_gone() {
  local id="$1" running
  [[ -n "$id" ]] || return 1
  if ! docker inspect "$id" >/dev/null 2>&1; then
    return 0
  fi
  running="$(docker inspect -f '{{.State.Running}}' "$id" 2>/dev/null || true)"
  [[ "$running" != true ]]
}

label_of() {
  docker inspect -f "{{index .Config.Labels \"$2\"}}" "$1" 2>/dev/null || true
}

attachment_row() {
  sql "SELECT generation, ipv4, mac, runtime_id, authorization, state FROM network_attachments WHERE environment_id = '$1' ORDER BY generation DESC, rowid DESC LIMIT 1"
}

runtime_row() {
  sql "SELECT generation, id, container_id FROM runtime_instances WHERE environment_id = '$1' ORDER BY generation DESC LIMIT 1"
}

same_id() {
  local a="$1" b="$2"
  [[ -n "$a" && -n "$b" && ( "$a" == "$b" || "$a" == "$b"* || "$b" == "$a"* ) ]]
}

lc() { tr 'A-F' 'a-f' <<<"${1:-}"; }

grant_row() {
  sql "SELECT g.ipv4, g.mac, g.state, g.port FROM gateway_destination_grants g JOIN exposure_routes r ON r.id = g.exposure_route_id WHERE r.exposure_id = '$1' AND g.state != 'REMOVED' ORDER BY g.rowid DESC LIMIT 1"
}

managed_net_of() {
  docker inspect -f '{{range $name, $cfg := .NetworkSettings.Networks}}{{println $name}}{{end}}' "$1" 2>/dev/null |
    awk '$1 != "" && $1 != "aic-control" { print; exit }'
}

bridge_of() {
  local net="$1" br id
  br="$(docker network inspect -f '{{index .Options "com.docker.network.bridge.name"}}' "$net" 2>/dev/null || true)"
  if [[ -z "$br" || "$br" == "<no value>" ]]; then
    id="$(docker network inspect -f '{{.Id}}' "$net" 2>/dev/null || true)"
    br="br-${id:0:12}"
  fi
  printf '%s\n' "$br"
}

packets() {
  local listing
  listing="$(nft list ruleset 2>/dev/null)" || return 1
  printf '%s\n' "$listing" | python3 -c '
import sys
comment = sys.argv[1]
total = 0
found = False
for line in sys.stdin:
    if ("comment \"" + comment + "\"") not in line or "packets" not in line:
        continue
    found = True
    parts = line.split()
    total += int(parts[parts.index("packets") + 1])
if not found:
    raise SystemExit(1)
print(total)
' "$1"
}

is_uint() { [[ "${1:-}" =~ ^[0-9]+$ ]]; }

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true

"$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17464 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" --exposure-bridge-output-identity >"$base/aicd.log" 2>&1 &
pid="$!"
if ! until_true 20 test -S "$base/aic.sock"; then
  fail "VG-05 aicd did not listen"
  echo "expose: $fails failed"
  exit 1
fi
runuser -u aic-gateway -- "$dir/aic-gateway" --control-socket "$gw_sock" --connect-timeout "$EXPOSURE_CONNECT_TIMEOUT" \
  --idle-timeout "$EXPOSURE_IDLE_TIMEOUT" --buffer-bytes "$EXPOSURE_BUFFER_BYTES" >"$base/gateway.log" 2>&1 &
gpid="$!"
gateway_up() { [[ "$(sql "SELECT connected FROM gateway_sessions" 2>/dev/null)" == 1 ]]; }
if ! until_true 20 gateway_up; then
  fail "VG-05 aic-gateway did not connect"
  echo "expose: $fails failed"
  exit 1
fi

ws="$(cli workspace create ex --idempotency-key ex-ws | awk '{print $1}')"
proj="$(cli project create ex --workspace "$ws" --idempotency-key ex-proj | awk '{print $1}')"

# One service definition is allowed per environment, and one live exposure per
# definition. Two published ports therefore need two environments.
start_published() {
  local name="$1" alias="$2" key="$3"
  local net env_id
  net="$(cli network create --project "$proj" --name "$name" --profile INTERNAL --idempotency-key "$key-net" | awk '{print $1}')"
  env_id="$(cli env create "$name" --project "$proj" --idempotency-key "$key-env" | awk '{print $1}')"
  cli network bind --project "$proj" --env "$env_id" --network "$net" --role PRIVATE >/dev/null
  cli network service --project "$proj" --env "$env_id" --network "$net" --port 3000 --protocol tcp --path / --alias "$alias" --success-status 200 >/dev/null
  cli env config "$name" --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key "$key-cfg" >/dev/null
  cli env start "$name" --project "$proj" --idempotency-key "$key-start" >/dev/null
  echo "$env_id"
}

env_id="$(start_published web web ex-web)"
env2="$(start_published api api ex-api)"
ready() {
  [[ "$(cli env get "$env_id" | awk 'NR==1 {print $4}')" == RUNNING ]] \
    && [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env_id' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]] \
    && [[ "$(cli env get "$env2" | awk 'NR==1 {print $4}')" == RUNNING ]] \
    && [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$env2' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]]
}
if ! until_true 90 ready; then
  fail "VG-05 the environment did not start"
  echo "expose: $fails failed"
  exit 1
fi
if ! install_serve "$env_id" 3000 || ! install_serve "$env2" 3000; then
  fail "VG-05 the lab server did not start in the workload"
  echo "expose: $fails failed"
  exit 1
fi

exp1="$(cli expose web 3000 --project "$proj" --idempotency-key ex-e1)"
exp1_id="$(awk '{print $1}' <<<"$exp1")"
port1="$(host_port_of "$exp1")"
exp2="$(cli expose api 3000 --project "$proj" --idempotency-key ex-e2 || true)"
exp2_id="$(awk '{print $1}' <<<"$exp2")"
port2="$(host_port_of "$exp2")"
port1_up() { curl -fsS --max-time 3 "http://127.0.0.1:${port1}/" >/dev/null; }
port2_up() { curl -fsS --max-time 3 "http://127.0.0.1:${port2}/" >/dev/null; }
until_true 40 port1_up || true
if [[ -n "$exp2_id" && "$exp2_id" != "$exp1_id" && -n "$port1" && -n "$port2" && "$port1" != "$port2" ]]; then
  until_true 40 port2_up || true
  if ! port1_up || ! port2_up; then
    fail "VG-05 a published port did not answer before revocation port1=${port1:-missing} port2=${port2:-missing}"
  else
    cli exposure disable "$exp1_id" --idempotency-key ex-dis1 >/dev/null || true
    sleep 2
    if curl -fsS --max-time 3 "http://127.0.0.1:${port2}/" >/dev/null; then
      pass "VG-05 revoking one exposure left the other published port answering"
    else
      fail "VG-05 the remaining exposure stopped answering after the other was disabled"
    fi
  fi
else
  fail "VG-05 a second exposure was not created id1=${exp1_id:-missing} id2=${exp2_id:-missing}"
fi

# Unexpected address reuse and unexpected endpoint reassignment.
# Recreate is asynchronous: drain, stop, and authorize outlast a 12s poll.
# Record Docker identity, a distinguishable wrong occupant, and packets.
# This records the packet result. It does not claim the stronger FR-84
# no-misdelivery guarantee.
watch_port="$port2"
watch_env="$env2"
watch_name=api
before_row="$(attachment_row "$watch_env")"
gen_before="$(awk '{print $1}' <<<"$before_row")"
ip_before="$(awk '{print $2}' <<<"$before_row")"
mac_before="$(awk '{print $3}' <<<"$before_row")"
runtime_before="$(awk '{print $4}' <<<"$before_row")"
old_wid="$(workload_id "$watch_env")"
old_label="$(label_of "$old_wid" aic.environment_id)"
watch="$base/reuse.watch"
: >"$watch"
(
  while true; do
    if curl -fsS --max-time 1 "http://127.0.0.1:${watch_port}/" >/dev/null 2>&1; then
      echo hit >>"$watch"
    fi
    sleep 0.05
  done
) &
watch_pid="$!"
cli env recreate "$watch_name" --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key ex-reuse >/tmp/aic-ex-reuse.txt 2>&1 || true
replaced=no
wid=""
replacement_ready() {
  local observed auth gen runtime label runtime_label cid inspected rt
  wid="$(workload_id "$watch_env")"
  observed="$(cli env get "$watch_env" | awk 'NR==1 {print $4}')"
  after_now="$(attachment_row "$watch_env")"
  gen="$(awk '{print $1}' <<<"$after_now")"
  runtime="$(awk '{print $4}' <<<"$after_now")"
  auth="$(awk '{print $5}' <<<"$after_now")"
  rt="$(runtime_row "$watch_env")"
  cid="$(awk '{print $3}' <<<"$rt")"
  label="$(label_of "$wid" aic.environment_id)"
  runtime_label="$(label_of "$wid" aic.runtime_id)"
  inspected="$(docker inspect -f '{{.Id}}' "$wid" 2>/dev/null || true)"
  [[ -n "$old_wid" && -n "$wid" && "$wid" != "$old_wid" ]] || return 1
  container_gone "$old_wid" || return 1
  [[ "$label" == "$watch_env" && "$old_label" == "$watch_env" ]] || return 1
  [[ "$observed" == RUNNING && "$auth" == AUTHORIZED ]] || return 1
  [[ -n "$gen_before" && -n "$gen" && "$gen" -gt "$gen_before" ]] || return 1
  same_id "$inspected" "$wid" || return 1
  same_id "$cid" "$wid" || return 1
  [[ -n "$runtime" && "$runtime" == "$runtime_label" && "$runtime" != "$runtime_before" ]] || return 1
  return 0
}
if until_true 90 replacement_ready; then
  replaced=yes
fi
install_serve "$watch_env" 3000 || true
kill "$watch_pid" 2>/dev/null || true
wait "$watch_pid" 2>/dev/null || true
watch_pid=""
after_row="$(attachment_row "$watch_env")"
gen_after="$(awk '{print $1}' <<<"$after_row")"
ip_after="$(awk '{print $2}' <<<"$after_row")"
mac_after="$(awk '{print $3}' <<<"$after_row")"
runtime_after="$(awk '{print $4}' <<<"$after_row")"
hits="$(wc -l <"$watch" | tr -d ' ')"
note "VG-05 replacement identity old=${old_wid:-missing} new=${wid:-missing} runtime_before=${runtime_before:-missing} runtime_after=${runtime_after:-missing} generation before=${gen_before:-missing} after=${gen_after:-missing}"
note "VG-05 unexpected reuse address before=${ip_before:-missing} after=${ip_after:-missing} mac before=${mac_before:-missing} after=${mac_after:-missing} answers_during_recreate=$hits"
if [[ -n "$ip_before" && "$ip_before" == "$ip_after" ]]; then
  note "VG-05 Docker reused the previous address on this recreate"
else
  note "VG-05 Docker did not reuse the previous address on this recreate"
fi
if [[ "$replaced" != yes || -z "$ip_before" || -z "$ip_after" ]]; then
  fail "VG-05 recreate did not produce a replacement identity old=${old_wid:-missing} new=${wid:-missing}"
else
  until_true 40 port2_up || true
  legit_body="$(curl -fsS --max-time 3 "http://127.0.0.1:${watch_port}/" || true)"
  grant_before="$(grant_row "$exp2_id")"
  grant_ip="$(awk '{print $1}' <<<"$grant_before")"
  grant_mac="$(awk '{print $2}' <<<"$grant_before")"
  grant_state="$(awk '{print $3}' <<<"$grant_before")"
  managed_net="$(managed_net_of "$wid")"
  bridge="$(bridge_of "$managed_net")"
  occupant_before="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{.MacAddress}}{{end}}' "$wid" 2>/dev/null || true)"
  note "VG-05 grant before reassignment ip=${grant_ip:-missing} mac=${grant_mac:-missing} state=${grant_state:-missing} occupant=${occupant_before:-missing} legit_body=${legit_body:-missing}"

  docker rm -f "$wid" >/dev/null 2>&1 || true
  docker rm -f "$wrong_name" >/dev/null 2>&1 || true
  wrong_started=no
  place_wrong() {
    docker rm -f "$wrong_name" >/dev/null 2>&1 || true
    docker run -d --name "$wrong_name" --network "$managed_net" --ip "$grant_ip" "$image" sleep 3600 >/dev/null
  }
  if [[ -n "$managed_net" && -n "$grant_ip" ]] && until_true 15 place_wrong; then
    wrong_started=yes
  fi
  wrong_id="$(docker inspect -f '{{.Id}}' "$wrong_name" 2>/dev/null || true)"
  wrong_pid_ns="$(docker inspect -f '{{.State.Pid}}' "$wrong_name" 2>/dev/null || true)"
  wrong_ip="$(docker inspect -f "{{with index .NetworkSettings.Networks \"$managed_net\"}}{{.IPAddress}}{{end}}" "$wrong_name" 2>/dev/null || true)"
  wrong_mac="$(docker inspect -f "{{with index .NetworkSettings.Networks \"$managed_net\"}}{{.MacAddress}}{{end}}" "$wrong_name" 2>/dev/null || true)"
  if [[ "$wrong_started" == yes && -n "$wrong_pid_ns" && "$wrong_pid_ns" != 0 ]]; then
    nsenter -t "$wrong_pid_ns" -n python3 -c '
import socket
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 3000))
s.listen(16)
body = b"WRONG-ENDPOINT\n"
resp = (
    b"HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n"
    % len(body)
) + body
while True:
    conn, _ = s.accept()
    try:
        conn.recv(4096)
        conn.sendall(resp)
    finally:
        conn.close()
' >/dev/null 2>&1 &
    wrong_http_pid="$!"
  fi
  wrong_local=""
  wrong_up() {
    wrong_local="$(nsenter -t "$wrong_pid_ns" -n python3 -c '
import socket
s = socket.create_connection(("127.0.0.1", 3000), 1)
s.sendall(b"GET / HTTP/1.0\r\nHost: wrong\r\n\r\n")
print(s.recv(256).decode("latin1"), end="")
' 2>/dev/null || true)"
    grep -q "$wrong_marker" <<<"$wrong_local"
  }
  if [[ -n "$wrong_http_pid" ]]; then
    until_true 10 wrong_up || true
  fi

  grant_pkts_before="$(packets gw_grant || true)"
  ident_pkts_before="$(packets gw_ident || true)"
  terminal_pkts_before="$(packets gw_terminal || true)"
  pcap="$base/reassign.pcap"
  dump_log="$base/reassign.tcpdump"
  : >"$dump_log"
  if ! command -v tcpdump >/dev/null 2>&1; then
    apt-get update -qq && apt-get install -y -qq tcpdump >/tmp/aic-expose-apt.log 2>&1 || true
  fi
  if command -v tcpdump >/dev/null 2>&1 && [[ -n "$bridge" && -n "$grant_ip" ]]; then
    tcpdump -n -i "$bridge" -w "$pcap" "host $grant_ip and tcp port 3000" >"$dump_log" 2>&1 &
    dump_pid="$!"
    sleep 0.3
  fi
  published_body="$(curl -sS --max-time 3 "http://127.0.0.1:${watch_port}/" || true)"
  published_code="$(curl -sS -o /dev/null -w '%{http_code}' --max-time 3 "http://127.0.0.1:${watch_port}/" || true)"
  sleep 0.5
  if [[ -n "$dump_pid" ]]; then
    kill "$dump_pid" 2>/dev/null || true
    wait "$dump_pid" 2>/dev/null || true
    dump_pid=""
  fi
  grant_pkts_after="$(packets gw_grant || true)"
  ident_pkts_after="$(packets gw_ident || true)"
  terminal_pkts_after="$(packets gw_terminal || true)"
  pcap_packets=missing
  if [[ -f "$pcap" ]] && command -v tcpdump >/dev/null 2>&1; then
    pcap_packets="$(tcpdump -nn -r "$pcap" 2>/dev/null | grep -cE '(^| )IP ' || true)"
  fi
  grant_after="$(grant_row "$exp2_id")"
  delivered=no
  if grep -q "$wrong_marker" <<<"$published_body"; then
    delivered=yes
  fi
  note "VG-05 wrong endpoint id=${wrong_id:-missing} ip=${wrong_ip:-missing} mac=${wrong_mac:-missing} local_marker=$(grep -q "$wrong_marker" <<<"$wrong_local" && echo yes || echo no)"
  note "VG-05 reassignment packets bridge=${bridge:-missing} pcap_packets=${pcap_packets} gw_grant ${grant_pkts_before:-missing}->${grant_pkts_after:-missing} gw_ident ${ident_pkts_before:-missing}->${ident_pkts_after:-missing} gw_terminal ${terminal_pkts_before:-missing}->${terminal_pkts_after:-missing}"
  note "VG-05 published probe code=${published_code:-missing} body=${published_body:-empty} wrong_marker_delivered=$delivered grant_after=${grant_after:-missing}"
  packet_observed=no
  if is_uint "$pcap_packets" || { is_uint "$grant_pkts_before" && is_uint "$grant_pkts_after"; } || { is_uint "$terminal_pkts_before" && is_uint "$terminal_pkts_after"; }; then
    packet_observed=yes
  fi
  if [[ "$wrong_started" == yes && "$wrong_ip" == "$grant_ip" && "$(lc "$wrong_mac")" != "$(lc "$grant_mac")" && "$wrong_id" != "$wid" ]] &&
    grep -q "$wrong_marker" <<<"$wrong_local" &&
    [[ "$packet_observed" == yes && -n "$published_code$published_body" ]]; then
    pass "VG-05 the unexpected-reuse packet result was recorded"
  else
    fail "VG-05 unexpected endpoint reassignment was not observed wrong_ip=${wrong_ip:-missing} grant_ip=${grant_ip:-missing} marker=$(grep -q "$wrong_marker" <<<"$wrong_local" && echo yes || echo no) packets=$packet_observed"
  fi
  docker rm -f "$wrong_name" >/dev/null 2>&1 || true
  if [[ -n "$wrong_http_pid" ]]; then
    kill "$wrong_http_pid" 2>/dev/null || true
    wait "$wrong_http_pid" 2>/dev/null || true
    wrong_http_pid=""
  fi
fi

echo "expose: $fails failed"
[[ "$fails" == 0 ]]
