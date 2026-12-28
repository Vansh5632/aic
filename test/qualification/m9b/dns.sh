#!/usr/bin/env bash
# VG-03 approved resolver. Lab VM only.
# Workload containers use the approved resolver and no host search domains.
# Recreate publishes a new address for the same alias. External DNS leaves
# only toward the approved resolver.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
udp_pid=""
tcp_pid=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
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
cli() { "$dir/aic" --socket "$base/aic.sock" "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
db = sqlite3.connect(sys.argv[1], timeout=5)
for row in db.execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))
db.commit()' "$db" "$1"
}
stop_capture() {
  local cap_pid="$1"
  [[ -n "$cap_pid" ]] || return 0
  kill -INT "$cap_pid" 2>/dev/null || true
  wait "$cap_pid" 2>/dev/null || true
}
stop_daemon() {
  stop_capture "$udp_pid"
  stop_capture "$tcp_pid"
  udp_pid=""
  tcp_pid=""
  [[ -n "$pid" ]] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null
  pid=""
}
trap 'stop_daemon; lab_reset' EXIT

getent group aic-gateway >/dev/null || groupadd --system aic-gateway
id aic-gateway >/dev/null 2>&1 || useradd --system --gid aic-gateway --home-dir /nonexistent --shell /usr/sbin/nologin --no-create-home aic-gateway
install -d -m 0700 /var/lib/aic/fw
install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
nft -f /var/lib/aic/fw/boot.nft || true

"$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17446 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >"$base/aicd.log" 2>&1 &
pid="$!"
if ! until_true 20 test -S "$base/aic.sock"; then
  fail "VG-03 dns aicd did not listen"
  cat "$base/aicd.log" >&2 || true
  echo "dns: $fails failed"
  exit 1
fi

ws="$(cli workspace create dns --idempotency-key dns-ws | awk '{print $1}')"
proj="$(cli project create dns --workspace "$ws" --idempotency-key dns-proj | awk '{print $1}')"
internal="$(cli network create --project "$proj" --name lan --profile INTERNAL --idempotency-key dns-lan | awk '{print $1}')"
inet="$(cli network create --project "$proj" --name wan --profile INTERNET_ENABLED --idempotency-key dns-wan | awk '{print $1}')"
client="$(cli env create client --project "$proj" --idempotency-key dns-client | awk '{print $1}')"
target="$(cli env create target --project "$proj" --idempotency-key dns-target | awk '{print $1}')"
edge="$(cli env create edge --project "$proj" --idempotency-key dns-edge | awk '{print $1}')"
cli env config client --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key dns-client-cfg >/dev/null
cli env config target --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key dns-target-cfg >/dev/null
cli env config edge --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key dns-edge-cfg >/dev/null
cli network bind --project "$proj" --env "$client" --network "$internal" --role SHARED >/dev/null
cli network bind --project "$proj" --env "$target" --network "$internal" --role SHARED >/dev/null
cli network bind --project "$proj" --env "$edge" --network "$inet" --role PRIVATE >/dev/null
cli network service --project "$proj" --env "$target" --network "$internal" --port 9 --protocol tcp --path / --alias target --success-status 200 >/dev/null

observed() { [[ "$(cli env get "$1" 2>/dev/null | awk 'NR==1 {print $4}')" == "$2" ]]; }
workload() { docker ps -q --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload"; }
workload_any() { docker ps -aq --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload"; }
sidecar() { docker ps -aq --filter "label=aic.environment_id=$1" --filter "label=aic.role=sidecar"; }
running() { observed "$1" RUNNING && [[ "$(docker inspect -f '{{.State.Running}}' "$(workload "$1")" 2>/dev/null)" == true ]]; }
authorized() { [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$1' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]]; }
ready() { running "$1" && authorized "$1"; }
ipv4() { sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$1' AND authorization = 'AUTHORIZED' AND ipv4 != '' ORDER BY rowid DESC LIMIT 1"; }
is_ipv4() { [[ "${1:-}" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; }
job_done() {
  local state
  state="$(cli job get "$1" 2>/dev/null | awk '{print $2}')"
  [[ "$state" == SUCCEEDED || "$state" == FAILED || "$state" == CANCELED || "$state" == TIMED_OUT || "$state" == LOST ]]
}
job_ok() { [[ "$(cli job get "$1" 2>/dev/null | awk '{print $2}')" == SUCCEEDED ]]; }
run_job() {
  cli job run --project "$proj" --env "$1" --log-max-bytes 4096 --idempotency-key "$2" -- "${@:3}" | awk '{print $1}'
}
lookup() {
  local env="$1" name="$2" key="$3" job addr
  job="$(run_job "$env" "$key" getent hosts "$name")"
  until_true 30 job_done "$job" || return 1
  job_ok "$job" || return 1
  addr="$(cli job logs "$job" | awk 'NR==1 {print $1}')"
  is_ipv4 "$addr" || return 1
  printf '%s\n' "$addr"
}
# oracle:vg03-stop-retires-empty-ip
# Stop leaves the workload container in place. Docker inspect JSON is the
# address observation: {{.IPAddress}} prints "invalid IP" when that JSON
# address is empty, which is not a live advertisement.
retired() {
  local leftover id nets
  observed "$1" STOPPED || return 1
  [[ -z "$(workload "$1")" ]] || return 1
  authorized "$1" && return 1
  leftover="$(workload_any "$1")"
  [[ -z "$leftover" ]] && return 0
  while IFS= read -r id; do
    [[ -n "$id" ]] || continue
    [[ "$(docker inspect -f '{{.State.Running}}' "$id" 2>/dev/null)" == false ]] || return 1
    nets="$(docker inspect -f '{{json .NetworkSettings.Networks}}' "$id" 2>/dev/null)" || return 1
    grep -Eq '"IPAddress":"[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+"' <<<"$nets" && return 1
  done <<<"$leftover"
  return 0
}
capture_valid() {
  local file="$1" log="$2" bytes dropped
  [[ -f "$file" ]] || return 1
  bytes="$(stat -c %s "$file" 2>/dev/null || echo 0)"
  [[ "$bytes" -ge 24 ]] || return 1
  tcpdump -nn -r "$file" >/dev/null 2>&1 || return 1
  grep -q 'listening on' "$log" 2>/dev/null || return 1
  grep -q 'packets captured' "$log" 2>/dev/null || return 1
  dropped="$(awk '/packets dropped by kernel/ { print $1; exit }' "$log")"
  [[ "${dropped:-}" == 0 ]]
}

cli env start client --project "$proj" --idempotency-key dns-client-start >/dev/null
cli env start target --project "$proj" --idempotency-key dns-target-start >/dev/null
cli env start edge --project "$proj" --idempotency-key dns-edge-start >/dev/null
if until_true 90 ready "$client" && until_true 90 ready "$target" && until_true 90 ready "$edge"; then
  :
else
  fail "VG-03 dns the environments did not start"
  cli env status client --project "$proj" >&2 || true
  cli env status target --project "$proj" >&2 || true
  cli env status edge --project "$proj" >&2 || true
  cat "$base/aicd.log" >&2 || true
  echo "dns: $fails failed"
  exit 1
fi

old_ip="$(ipv4 "$target")"
got="$(lookup client target dns-lookup-1 || true)"
if is_ipv4 "$old_ip" && [[ "$got" == "$old_ip" ]]; then
  pass "VG-03 alias lookup before recreate returned the current address"
else
  fail "VG-03 alias lookup before recreate returned ${got:-missing} want ${old_ip:-missing}"
  docker inspect -f '{{json .NetworkSettings.Networks}}' "$(workload "$target")" >&2 || true
fi

# Docker IPAM hands out the lowest free address. A plain recreate reused
# 10.210.0.3, so the retired address is occupied by a same-network peer
# before the target is created again.
cli env stop target --project "$proj" --idempotency-key dns-target-stop >/dev/null
if ! until_true 90 retired "$target"; then
  fail "VG-03 target stop did not retire the old workload address"
  cli env status target --project "$proj" >&2 || true
  docker inspect -f '{{json .NetworkSettings.Networks}}' "$(workload_any "$target")" >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
holder="$(cli env create holder --project "$proj" --idempotency-key dns-holder | awk '{print $1}')"
cli env config holder --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key dns-holder-cfg >/dev/null
cli network bind --project "$proj" --env "$holder" --network "$internal" --role SHARED >/dev/null
cli env start holder --project "$proj" --idempotency-key dns-holder-start >/dev/null
if ! until_true 90 ready "$holder"; then
  fail "VG-03 same-network holder did not start"
  cli env status holder --project "$proj" >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
holder_ip="$(ipv4 "$holder")"

cli env recreate target --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key dns-recreate >/dev/null
if ! until_true 90 ready "$target"; then
  fail "VG-03 recreate did not start the target"
  cli env status target --project "$proj" >&2 || true
  cat "$base/aicd.log" >&2 || true
fi
new_ip="$(ipv4 "$target")"
fresh=""
for i in $(seq 1 40); do
  fresh="$(lookup client target "dns-lookup-after-$i" || true)"
  [[ -n "$new_ip" && "$fresh" == "$new_ip" && "$new_ip" != "$old_ip" ]] && break
  sleep 1
done
# oracle:vg03-alias-matches-new-address
if is_ipv4 "$old_ip" && is_ipv4 "$new_ip" && is_ipv4 "$fresh" && is_ipv4 "$holder_ip" \
  && [[ "$new_ip" != "$old_ip" && "$fresh" == "$new_ip" && "$holder_ip" == "$old_ip" ]]; then
  pass "VG-03 fresh resolution after recreate returned the new address"
else
  fail "VG-03 fresh resolution after recreate returned ${fresh:-missing} old ${old_ip:-missing} new ${new_ip:-missing} holder ${holder_ip:-missing}"
fi

wid="$(workload "$edge")"
dns_json="$(docker inspect -f '{{json .HostConfig.Dns}}' "$wid" 2>/dev/null || true)"
search_json="$(docker inspect -f '{{json .HostConfig.DnsSearch}}' "$wid" 2>/dev/null || true)"
side="$(sidecar "$edge")"
side_dns="$(docker inspect -f '{{json .HostConfig.Dns}}' "$side" 2>/dev/null || true)"
side_search="$(docker inspect -f '{{json .HostConfig.DnsSearch}}' "$side" 2>/dev/null || true)"
if [[ -n "$wid" && -n "$side" && "$dns_json" == "[\"$APPROVED_RESOLVER\"]" && "$search_json" == "[\".\"]" && "$side_dns" == "null" && "$side_search" == "null" ]]; then
  pass "VG-03 docker inspect shows only the approved resolver and no host search"
else
  fail "VG-03 docker inspect dns=${dns_json:-missing} search=${search_json:-missing} sidecar dns=${side_dns:-missing} search=${side_search:-missing}"
fi

resolv="$(docker exec "$wid" cat /etc/resolv.conf 2>/dev/null || true)"
if [[ -n "$wid" && -n "$resolv" ]] && grep -qE '^nameserver[[:space:]]' <<<"$resolv" && ! grep -qE '^search[[:space:]]' <<<"$resolv"; then
  pass "VG-03 search did not append a host domain"
else
  fail "VG-03 resolv.conf still has a host search domain"
  printf '%s\n' "$resolv" >&2
fi

uplink="$(ip route get 1.1.1.1 | awk '{for (i=1;i<=NF;i++) if ($i=="dev") print $(i+1); exit}')"
if ! command -v tcpdump >/dev/null 2>&1; then
  apt-get update -qq && apt-get install -y -qq tcpdump >/tmp/aic-dns-apt.log 2>&1 || true
fi
rm -f "$base/dns-udp.pcap" "$base/dns-tcp.pcap"
udp_text=""
queries=""
if [[ -z "$uplink" ]] || ! command -v tcpdump >/dev/null 2>&1; then
  fail "VG-03 unique-name uplink queries were not confined to ${APPROVED_RESOLVER}"
else
  tcpdump -n -i "$uplink" -w "$base/dns-udp.pcap" udp port 53 >"$base/dns-udp.log" 2>&1 &
  udp_pid=$!
  sleep 0.5
  if ! kill -0 "$udp_pid" 2>/dev/null; then
    fail "VG-03 unique-name uplink queries were not confined to ${APPROVED_RESOLVER}"
    cat "$base/dns-udp.log" >&2 || true
  else
    dnsname="aic-dns-$$.invalid"
    dnsjob="$(run_job edge dns-unique timeout 5 getent hosts "$dnsname")"
    until_true 20 job_done "$dnsjob" || true
    sleep 1
    stop_capture "$udp_pid"
    udp_pid=""
    if capture_valid "$base/dns-udp.pcap" "$base/dns-udp.log"; then
      udp_text="$(tcpdump -nn -r "$base/dns-udp.pcap" 2>/dev/null || true)"
      named="$(grep -F "$dnsname" <<<"$udp_text" || true)"
      queries="$(grep -E ' > [0-9.]+\.53:' <<<"$named" || true)"
    fi
    if [[ -n "$queries" ]] && ! grep -v " > ${APPROVED_RESOLVER}\\.53:" <<<"$queries" | grep -q .; then
      pass "VG-03 a unique name was queried on the uplink only toward the approved resolver"
    else
      fail "VG-03 unique-name uplink queries were not confined to ${APPROVED_RESOLVER}"
      printf '%s\n' "$udp_text" >&2
      cat "$base/dns-udp.log" >&2 || true
    fi
  fi
fi

tcp_n=""
if [[ -z "$uplink" ]] || ! command -v tcpdump >/dev/null 2>&1; then
  fail "VG-03 TCP DNS to 8.8.8.8 left the host"
else
  tcpdump -n -i "$uplink" -w "$base/dns-tcp.pcap" tcp port 53 and host 8.8.8.8 >"$base/dns-tcp.log" 2>&1 &
  tcp_pid=$!
  sleep 0.5
  if ! kill -0 "$tcp_pid" 2>/dev/null; then
    fail "VG-03 TCP DNS to 8.8.8.8 left the host"
    cat "$base/dns-tcp.log" >&2 || true
  else
    tcpjob="$(run_job edge dns-tcp timeout 3 bash -c 'echo >/dev/tcp/8.8.8.8/53')"
    until_true 20 job_done "$tcpjob" || true
    sleep 1
    stop_capture "$tcp_pid"
    tcp_pid=""
    if capture_valid "$base/dns-tcp.pcap" "$base/dns-tcp.log"; then
      tcp_n="$(tcpdump -nn -r "$base/dns-tcp.pcap" 2>/dev/null | grep -cE '(^| )IP ' || true)"
    fi
    if [[ "${tcp_n:-}" == 0 ]]; then
      pass "VG-03 TCP DNS to another address did not leave"
    else
      fail "VG-03 TCP DNS to 8.8.8.8 left the host"
      tcpdump -nn -r "$base/dns-tcp.pcap" >&2 || true
      cat "$base/dns-tcp.log" >&2 || true
    fi
  fi
fi

echo "dns: $fails failed"
[[ "$fails" == 0 ]]
