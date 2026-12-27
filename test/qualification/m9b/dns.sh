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
stop_daemon() {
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
sidecar() { docker ps -aq --filter "label=aic.environment_id=$1" --filter "label=aic.role=sidecar"; }
running() { observed "$1" RUNNING && [[ "$(docker inspect -f '{{.State.Running}}' "$(workload "$1")" 2>/dev/null)" == true ]]; }
authorized() { [[ "$(sql "SELECT authorization FROM network_attachments WHERE environment_id = '$1' ORDER BY rowid DESC LIMIT 1")" == AUTHORIZED ]]; }
ready() { running "$1" && authorized "$1"; }
ipv4() { sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$1' ORDER BY rowid DESC LIMIT 1"; }
job_done() {
  local state
  state="$(cli job get "$1" 2>/dev/null | awk '{print $2}')"
  [[ "$state" == SUCCEEDED || "$state" == FAILED || "$state" == CANCELED || "$state" == TIMED_OUT || "$state" == LOST ]]
}
run_job() {
  cli job run --project "$proj" --env "$1" --log-max-bytes 4096 --idempotency-key "$2" -- "${@:3}" | awk '{print $1}'
}
lookup() {
  local env="$1" name="$2" key="$3" job
  job="$(run_job "$env" "$key" getent hosts "$name")"
  until_true 30 job_done "$job" || return 1
  cli job logs "$job" | awk 'NR==1 {print $1}'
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
if [[ -n "$old_ip" && "$got" == "$old_ip" ]]; then
  :
else
  fail "VG-03 alias lookup before recreate returned ${got:-missing} want ${old_ip:-missing}"
  docker inspect -f '{{json .NetworkSettings.Networks}}' "$(workload "$target")" >&2 || true
fi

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
  [[ -n "$new_ip" && "$fresh" == "$new_ip" && "$fresh" != "$old_ip" ]] && break
  sleep 1
done
if [[ -n "$new_ip" && "$fresh" == "$new_ip" ]]; then
  pass "VG-03 fresh resolution after recreate returned the new address"
else
  fail "VG-03 fresh resolution after recreate returned ${fresh:-missing} old ${old_ip:-missing} new ${new_ip:-missing}"
fi

wid="$(workload "$edge")"
dns_json="$(docker inspect -f '{{json .HostConfig.Dns}}' "$wid" 2>/dev/null || true)"
search_json="$(docker inspect -f '{{json .HostConfig.DnsSearch}}' "$wid" 2>/dev/null || true)"
side="$(sidecar "$edge")"
side_dns="$(docker inspect -f '{{json .HostConfig.Dns}}' "$side" 2>/dev/null || true)"
side_search="$(docker inspect -f '{{json .HostConfig.DnsSearch}}' "$side" 2>/dev/null || true)"
if [[ "$dns_json" == "[\"$APPROVED_RESOLVER\"]" && "$search_json" == "[\".\"]" && "$side_dns" == "null" && "$side_search" == "null" ]]; then
  pass "VG-03 docker inspect shows only the approved resolver and no host search"
else
  fail "VG-03 docker inspect dns=${dns_json:-missing} search=${search_json:-missing} sidecar dns=${side_dns:-missing} search=${side_search:-missing}"
fi

resolv="$(docker exec "$wid" cat /etc/resolv.conf 2>/dev/null || true)"
if ! grep -qE '^search[[:space:]]' <<<"$resolv"; then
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
tcpdump -n -i "$uplink" -w "$base/dns-udp.pcap" udp port 53 >"$base/dns-udp.log" 2>&1 &
udp_pid=$!
sleep 0.5
dnsname="aic-dns-$$.invalid"
dnsjob="$(run_job edge dns-unique timeout 5 getent hosts "$dnsname")"
until_true 20 job_done "$dnsjob" || true
sleep 1
kill "$udp_pid" 2>/dev/null || true
wait "$udp_pid" 2>/dev/null || true
udp_text="$(tcpdump -nn -r "$base/dns-udp.pcap" 2>/dev/null || true)"
named="$(grep -F "$dnsname" <<<"$udp_text" || true)"
queries="$(grep -E ' > [0-9.]+\.53:' <<<"$named" || true)"
if [[ -n "$queries" ]] && ! grep -v " > ${APPROVED_RESOLVER}\\.53:" <<<"$queries" | grep -q .; then
  pass "VG-03 a unique name was queried on the uplink only toward the approved resolver"
else
  fail "VG-03 unique-name uplink queries were not confined to ${APPROVED_RESOLVER}"
  printf '%s\n' "$udp_text" >&2
  cat "$base/dns-udp.log" >&2 || true
fi

tcpdump -n -i "$uplink" -w "$base/dns-tcp.pcap" tcp port 53 and host 8.8.8.8 >"$base/dns-tcp.log" 2>&1 &
tcp_pid=$!
sleep 0.5
tcpjob="$(run_job edge dns-tcp timeout 3 bash -c 'echo >/dev/tcp/8.8.8.8/53')"
until_true 20 job_done "$tcpjob" || true
sleep 1
kill "$tcp_pid" 2>/dev/null || true
wait "$tcp_pid" 2>/dev/null || true
tcp_n="$(tcpdump -nn -r "$base/dns-tcp.pcap" 2>/dev/null | grep -cE '(^| )IP ' || true)"
if [[ "${tcp_n:-0}" == 0 ]]; then
  pass "VG-03 TCP DNS to another address did not leave"
else
  fail "VG-03 TCP DNS to 8.8.8.8 left the host"
  tcpdump -nn -r "$base/dns-tcp.pcap" >&2 || true
fi

echo "dns: $fails failed"
[[ "$fails" == 0 ]]
