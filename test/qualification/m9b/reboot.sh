#!/usr/bin/env bash
# VG-06 host reboot and power cut, guest half. m9b.sh runs one phase at a time
# and restarts the VM between them. Lab VM only.
#
# Two witness containers sit on a bridge with the managed prefix that aicd does
# not know. Docker starts them before aicd, and they never stop trying each
# other, the host, and an outside address. No frame of theirs may ever pass.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
data=/var/lib/aic/platform
bin=/usr/lib/aic
db="$data/aic.db"
vars="$data/suite.env"
wire=/run/aic-witness.log
wbr="${FW_BRIDGE_PREFIX}witness"
fails=0
# shellcheck disable=SC1090
[[ -f "$vars" ]] && source "$vars"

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
keep() { printf '%s=%q\n' "$1" "$2" >>"$vars"; declare -g "$1=$2"; }

cli() { "$bin/aic" --socket /run/aic/aicd.sock "$@"; }
sql() {
  python3 -c 'import sqlite3,sys
db = sqlite3.connect(sys.argv[1], timeout=10)
for row in db.execute(sys.argv[2]):
    print("\t".join("" if c is None else str(c) for c in row))
db.commit()' "$db" "$1"
}
id_of() { local v="env_$1"; echo "${!v:-}"; }
workload() { docker ps -aq --no-trunc --filter "label=aic.environment_id=$(id_of "$1")" --filter "label=aic.role=workload"; }
observed() { [[ "$(cli env get "$(id_of "$1")" 2>/dev/null | awk 'NR==1 {print $4}')" == "$2" ]]; }
# Just after a restart the database still holds the state from before it.
running() { observed "$1" RUNNING && [[ "$(docker inspect -f '{{.State.Running}}' "$(workload "$1")" 2>/dev/null)" == true ]]; }
started_at() { docker inspect -f '{{.State.StartedAt}}' "$(workload "$1")"; }
starts() { docker events --since 0 --until "$(date +%s)" --filter type=container --filter event=start --format '{{.Actor.ID}}' | grep -c "$(workload "$1")"; }
job_is() { [[ "$(cli job get "$1" 2>/dev/null | awk 'NR==1 {print $2}')" == "$2" ]]; }
authorized() { [[ "$(sql "SELECT state, authorization FROM network_attachments WHERE environment_id = '$(id_of "$1")' ORDER BY rowid DESC LIMIT 1")" == "ATTACHED	AUTHORIZED" ]]; }
address() { sql "SELECT ipv4 FROM network_attachments WHERE environment_id = '$(id_of "$1")' ORDER BY rowid DESC LIMIT 1"; }
lines() { grep -cx "$2" "$data/storage/resources/$1/payload/ran" 2>/dev/null; }
guard() { nft list table inet "$FW_BOOT_INET_TABLE" >/dev/null 2>&1; }
no_guard() { ! guard; }
aicd_pid() { systemctl show -p MainPID --value aicd.service; }
listening() { [[ -S /run/aic/aicd.sock ]] && cli workspace list >/dev/null 2>&1; }

serve() {
  docker cp "$dir/m8-serve" "$(workload "$1"):/m8-serve" >/dev/null
  docker exec -d "$(workload "$1")" /m8-serve :3000
}
published() { curl -fsS --max-time 3 "http://127.0.0.1:$host_port/" >/dev/null 2>&1; }
peers_talk() { docker exec "$(workload web)" timeout 2 bash -c "exec 3<>/dev/tcp/$(address peer)/3000" 2>/dev/null; }

counter() { nft -j list ruleset | python3 -c 'import json,sys
total = 0
for item in json.load(sys.stdin)["nftables"]:
    rule = item.get("rule", {})
    if rule.get("table") == "aic_witness" and rule.get("comment") == sys.argv[1]:
        total += sum(e["counter"]["packets"] for e in rule["expr"] if "counter" in e)
print(total)' "$1"; }
tried_more() { [[ "$(counter tried)" -gt "$1" ]]; }
# silent NAME fails when a witness frame passed, or when the witnesses were idle.
silent() {
  local before tried passed
  before="$(counter tried)"
  until_true 15 tried_more "$before"
  tried="$(counter tried)"
  passed="$(counter passed)"
  if [[ "$tried" -gt "$before" && "$passed" == 0 ]]; then
    pass "$1"
  else
    fail "$1, tried=$before..$tried passed=$passed"
  fi
}

# The boot log of nft shows the order in which rules came and went.
last_line() { grep -nE "$1" "$wire" | tail -n 1 | cut -d: -f1; }
first_line() { grep -nE "$1" "$wire" | head -n 1 | cut -d: -f1; }
guard_went_after() {
  local rule gone
  rule="$(first_line "add rule $1 ")"
  gone="$(last_line "delete table inet $FW_BOOT_INET_TABLE")"
  [[ -n "$rule" && -n "$gone" && "$rule" -lt "$gone" ]]
}

# The counters sit behind the last platform rule of each path, so they count only
# what every rule let through.
witness_up() {
  cat >/etc/aic-witness.nft <<NFT
table bridge aic_witness
delete table bridge aic_witness
table bridge aic_witness {
  chain seen { type filter hook prerouting priority -500; policy accept; meta ibrname "$wbr" counter comment "tried"; }
  chain peers { type filter hook forward priority 500; policy accept; meta ibrname "$wbr" counter comment "passed"; }
}
table inet aic_witness
delete table inet aic_witness
table inet aic_witness {
  chain host { type filter hook input priority 500; policy accept; iifname "$wbr" counter comment "passed"; }
  chain outside { type filter hook forward priority 500; policy accept; iifname "$wbr" counter comment "passed"; }
}
NFT
  cat >/etc/systemd/system/aic-witness.service <<UNIT
[Unit]
Description=AIC reboot suite counters
DefaultDependencies=no
After=local-fs.target
Before=aic-fw.service docker.service
[Service]
ExecStartPre=/usr/sbin/nft -f /etc/aic-witness.nft
ExecStart=/usr/sbin/nft monitor
StandardOutput=file:$wire
[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable --now aic-witness.service 2>/dev/null
  docker network create --subnet 10.250.7.0/24 -o "com.docker.network.bridge.name=$wbr" aic-witness >/dev/null
  # A fixed neighbour entry makes the witnesses send IP frames, not only ARP.
  # shellcheck disable=SC2016
  local loop='arp -s "$PEER" "$PEER_MAC"; while :; do nc -w 1 "$PEER" 3000 </dev/null >/dev/null 2>&1; nc -w 1 10.250.7.1 22 </dev/null; nc -w 1 1.1.1.1 443 </dev/null; ping -c 1 -W 1 "$PEER"; sleep 0.2; done'
  docker run -d --name aic-witness-a --restart always --cap-add NET_ADMIN --network aic-witness --ip 10.250.7.10 --mac-address 02:aa:00:00:00:10 \
    -e PEER=10.250.7.11 -e PEER_MAC=02:aa:00:00:00:11 alpine:latest sh -c "$loop" >/dev/null
  docker run -d --name aic-witness-b --restart always --cap-add NET_ADMIN --network aic-witness --ip 10.250.7.11 --mac-address 02:aa:00:00:00:11 \
    -e PEER=10.250.7.10 -e PEER_MAC=02:aa:00:00:00:10 alpine:latest sh -c "$loop" >/dev/null
}
passed_some() { [[ "$(counter passed)" -gt 10 ]]; }

make_env() {
  local name="$1" net="$2"
  keep "env_$name" "$(cli env create "$name" --project "$proj" --idempotency-key "rb-$name" | awk '{print $1}')"
  cli env config "$name" --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key "rb-$name-config" >/dev/null
  [[ -z "$net" ]] || cli network bind --project "$proj" --env "$(id_of "$name")" --network "$net" --role SHARED >/dev/null
}
make_data() {
  local row
  row="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 1000 --idempotency-key "rb-data-$1" | awk '{print $1, $4}')"
  keep "data_$1" "${row% *}"
  cli env bind "$(id_of "$1")" --project "$proj" --resource "${row% *}" --target /data --mode EXCLUSIVE_RW --generation "${row#* }" --idempotency-key "rb-bind-$1" >/dev/null
}
make_net() { cli network create --project "$proj" --name "$1" --profile INTERNAL --idempotency-key "rb-net-$1" | awk '{print $1}'; }
start_env() { cli env start "$1" --project "$proj" --idempotency-key "rb-start-$1-${2:-0}" >/dev/null && until_true 60 running "$1"; }
submit() { cli job run --project "$proj" --env "$1" --log-max-bytes 4096 --idempotency-key "rb-$2" -- sh -c "echo $2 >>/data/ran; sync; $3" | awk '{print $1}'; }
submitted() { keep "$1" "$(submit "${@:2}" 2>/dev/null)"; [[ -n "${!1}" ]]; }

# leave_jobs leaves one job running, and one waiting because its network is held.
leave_jobs() {
  until_true 30 submitted job_run web "$1-run" "exec sleep 900" || fail "VG-06 $1 the running job was not accepted"
  until_true 30 job_is "$job_run" RUNNING || fail "VG-06 $1 no job was running before the restart"
  until_true 10 test "$(lines "$data_web" "$1-run")" = 1
  sql "INSERT INTO quarantine_records (id, scope, resource_id, generation, reason, state, detected_at) VALUES ('suite-$1', 'NETWORK', '$net_jobs', 1, 'policy_unverified', 'REQUESTED', 't')"
  sql "UPDATE network_resources SET quarantined = 1 WHERE id = '$net_jobs'"
  until_true 30 submitted job_wait later "$1-wait" true || fail "VG-06 $1 the waiting job was not accepted"
  sleep 3
  job_is "$job_wait" PENDING || fail "VG-06 $1 no job was waiting before the restart"
  keep round "$1"
  keep old_start "$(started_at web)"
}

# after_boot LABEL checks everything a healthy restart must give back.
after_boot() {
  local label="$1" name
  check "VG-06 $label: aicd answers without a manual repair" until_true 90 listening
  check "VG-06 $label: the boot guard is removed" until_true 60 no_guard
  check "VG-06 $label: the guard went only after the platform rules were loaded" guard_went_after "bridge $FW_BRIDGE_TABLE"
  for name in web peer later plain; do
    until_true 90 running "$name" || fail "VG-06 $label: $name did not start"
  done
  until_true 60 authorized web && until_true 60 authorized peer || fail "VG-06 $label: an endpoint was not authorized"
  serve web
  serve peer
  check "VG-06 $label: the network of a connected environment works" until_true 20 peers_talk
  check "VG-06 $label: the published port answers" until_true 90 published
  check "FR-25 $label: the interrupted job is LOST" until_true 30 job_is "$job_run" LOST
  check "VG-06 $label: the waiting job finished" until_true 60 job_is "$job_wait" SUCCEEDED
  sleep 10
  check "FR-25 $label: the interrupted job ran once" test "$(lines "$data_web" "$round-run")" = 1
  check "FR-25 $label: the waiting job ran once" test "$(lines "$data_later" "$round-wait")" = 1
  local once=0
  for name in web peer later plain; do
    [[ "$(starts "$name")" == 1 ]] || { once=1; echo "NOTE $name started $(starts "$name") times"; }
  done
  check "ADR-0011 $label: every environment started once" test "$once" = 0
  check "ADR-0011 $label: the container was started again" test "$(started_at web)" != "$old_start"
  silent "VG-06 $label: no witness frame passed since boot"
}

report() {
  echo "INFO $1 aicd peak memory $(systemctl show -p MemoryPeak --value aicd.service) bytes, control slice peak $(cat /sys/fs/cgroup/platform.slice/platform-control.slice/memory.peak) of $(cat /sys/fs/cgroup/platform.slice/platform-control.slice/memory.max)"
}
finish() {
  sync
  if [[ "$fails" != 0 ]]; then
    journalctl -b -u aicd.service --no-pager | tail -n 40
  fi
  echo "reboot phase $phase: $fails failed"
  [[ "$fails" == 0 ]]
  exit
}

phase="${1:-}"
case "$phase" in
setup)
  systemctl disable --now aicd.service aic-gateway.service >/dev/null 2>&1
  rm -rf "$data"
  install -d -m 0751 "$data"
  bash "$dir/lab/systemd/install.sh" "$dir/lab"
  for name in aicd aic aic-fw aic-sidecar aic-gateway aic-launcher; do
    install -m 0755 "$dir/$name" "$bin/$name"
  done
  rm -rf "$bin/migrations"
  cp -r "$dir/migrations" "$bin/migrations"
  install -m 0600 -o root -g root "$dir/boot.nft" /var/lib/aic/fw/boot.nft
  witness_up
  # Control: without the guard, the same traffic must reach the counters.
  nft delete table inet "$FW_BOOT_INET_TABLE" 2>/dev/null
  nft delete table bridge "$FW_BOOT_BRIDGE_TABLE" 2>/dev/null
  check "VG-06 control: witness traffic passes without the guard" until_true 30 passed_some
  nft -f /var/lib/aic/fw/boot.nft
  nft -f /etc/aic-witness.nft
  silent "VG-06 control: the guard stops the witness traffic"

  systemctl enable --now aicd.service aic-gateway.service 2>/dev/null
  if ! until_true 40 listening; then
    fail "VG-06 aicd did not start as a service"
    finish
  fi
  check "VG-06 aicd runs in its configured cgroup" grep -qx "0::$PROBE_CGROUP" "/proc/$(aicd_pid)/cgroup"
  keep proj "$(cli project create rb --workspace "$(cli workspace create rb --idempotency-key rb-ws | awk '{print $1}')" --idempotency-key rb-proj | awk '{print $1}')"
  keep net_main "$(make_net main)"
  keep net_jobs "$(make_net jobs)"
  keep net_lone "$(make_net lone)"
  make_env web "$net_main"
  make_env peer "$net_main"
  make_env later "$net_jobs"
  make_env lone "$net_lone"
  make_env plain ""
  make_data web
  make_data later
  cli network service --project "$proj" --env "$env_web" --network "$net_main" --port 3000 --protocol tcp --path / --alias web --success-status 200 >/dev/null
  for name in web peer later plain; do
    start_env "$name" || fail "VG-06 setup: $name did not start"
  done
  until_true 60 authorized web
  serve web
  keep host_port "$(cli expose web 3000 --project "$proj" --idempotency-key rb-expose | awk '{print $4}' | awk -F: '{print $2}')"
  check "VG-06 setup: the published port answers" until_true 60 published
  leave_jobs clean
  ;;
clean)
  after_boot "clean reboot"
  report "clean reboot"
  leave_jobs cut
  make_env fresh ""
  sync
  # The host cuts the power as soon as this command returns.
  cli env start fresh --project "$proj" --idempotency-key rb-start-fresh >/dev/null || fail "VG-06 power cut: the new environment was not accepted"
  echo "reboot phase $phase: $fails failed"
  [[ "$fails" == 0 ]]
  exit
  ;;
cut)
  after_boot "power cut"
  check "VG-06 power cut: an environment requested just before it starts" until_true 60 running fresh
  check "VG-06 power cut: the database is intact" test "$(sql 'PRAGMA integrity_check')" = ok
  check "VG-06 power cut: no certificate or key is empty" test -z "$(find "$data/ca" -type f -size 0)"
  cli env stop fresh --project "$proj" --idempotency-key rb-stop-fresh >/dev/null

  # Remove the bridge of a network behind the platform.
  docker network rm "$(sql "SELECT docker_id FROM network_instances WHERE network_id = '$net_lone'")" >/dev/null
  enforced() { [[ "$(sql "SELECT state FROM quarantine_records WHERE resource_id = '$net_lone' AND reason = 'drift'")" == ENFORCED ]]; }
  check "VG-06 a network whose bridge is gone is quarantined in the kernel" until_true 40 enforced
  leave_jobs held
  ;;
held)
  lone_bridge="$(sql "SELECT bridge_name FROM network_instances WHERE network_id = '$net_lone'")"
  after_boot "reboot with a quarantine"
  check "VG-06 reboot with a quarantine: the network is still blocked" \
    grep -q "ibrname \"$lone_bridge\" .*drop" <(nft list table bridge "$FW_QUARANTINE_BRIDGE_TABLE")
  check "VG-06 reboot with a quarantine: the block came before the guard went" guard_went_after "bridge $FW_QUARANTINE_BRIDGE_TABLE"
  check "VG-06 reboot with a quarantine: only that network is blocked" \
    test "$(sql "SELECT count(*), max(resource_id) FROM quarantine_records WHERE state != 'RELEASED'")" = "1	$net_lone"

  leave_jobs broken
  mv "$bin/aic-fw" "$bin/aic-fw.away"
  printf '#!/bin/sh\necho "helper is broken" >&2\nexit 1\n' >"$bin/aic-fw"
  chmod 0755 "$bin/aic-fw"
  ;;
broken)
  check "VG-06 failed rebuild: aicd stays up" until_true 90 listening
  check "VG-06 failed rebuild: an offline environment starts" until_true 90 running plain
  sleep 35
  check "VG-06 failed rebuild: the guard stays" guard
  check "VG-06 failed rebuild: a connected environment does not start" test "$(starts web)$(starts peer)$(starts later)" = 000
  check "VG-06 failed rebuild: status says why" grep -q "waiting for the host firewall" <(cli env status web --project "$proj")
  silent "VG-06 failed rebuild: no witness frame passed"
  before_pid="$(aicd_pid)"
  mv "$bin/aic-fw.away" "$bin/aic-fw"
  after_boot "repaired rebuild"
  check "VG-06 repaired rebuild: aicd was not restarted" test "$(aicd_pid)" = "$before_pid"

  # An aicd restart in the same boot must not disturb a running environment.
  before="$(started_at web)"
  rm -f /run/aic-peer.log
  (
    end=$((SECONDS + 25))
    while ((SECONDS < end)); do
      if peers_talk; then echo ok; else echo lost; fi
      sleep 0.2
    done >/run/aic-peer.log
  ) &
  talk=$!
  sleep 3
  systemctl restart aicd.service
  check "VG-06 aicd restart: aicd answers" until_true 30 listening
  wait "$talk"
  check "VG-06 aicd restart: the running environment kept its network" \
    test "$(grep -c ok /run/aic-peer.log)" -gt 20 -a "$(grep -c lost /run/aic-peer.log)" = 0
  check "VG-06 aicd restart: the environment was not restarted" test "$(started_at web)" = "$before"
  check "VG-06 aicd restart: the published port answers" until_true 60 published
  silent "VG-06 aicd restart: no witness frame passed"

  for how in restart crash; do
    since="$(date +%s)"
    if [[ "$how" == restart ]]; then
      systemctl restart docker.service
    else
      kill -9 "$(systemctl show -p MainPID --value docker.service)"
      sleep 3
    fi
    check "VG-06 Docker $how: Docker and aicd answer" until_true 90 eval 'docker info >/dev/null 2>&1 && listening'
    check "VG-06 Docker $how: the firewall was rebuilt" until_true 90 no_guard
    check "ADR-0011 Docker $how: the environment is recorded STOPPED" until_true 60 observed web STOPPED
    sleep 15
    ran="$(docker events --since "$since" --until "$(date +%s)" --filter type=container --filter event=start --format '{{.Actor.ID}}' | grep -c "$(workload web)")"
    check "ADR-0011 Docker $how: the environment stays stopped in the same boot" test "$ran" = 0
    silent "VG-06 Docker $how: no witness frame passed"
    start_env web "$how" && start_env peer "$how" && until_true 60 authorized web && until_true 60 authorized peer
    serve web
    serve peer
    check "VG-06 Docker $how: an owner start works again" until_true 60 peers_talk
  done
  report "last phase"
  ;;
cleanup)
  docker rm -f aic-witness-a aic-witness-b >/dev/null 2>&1
  lab_reset
  systemctl disable --now aic-witness.service >/dev/null 2>&1
  rm -f /etc/systemd/system/aic-witness.service /etc/aic-witness.nft "$wire" /run/aic-peer.log
  systemctl daemon-reload
  nft delete table bridge aic_witness 2>/dev/null
  nft delete table inet aic_witness 2>/dev/null
  nft -f /var/lib/aic/fw/boot.nft
  rm -rf "$data"
  exit 0
  ;;
*)
  echo "usage: reboot.sh setup|clean|cut|held|broken|cleanup" >&2
  exit 2
  ;;
esac
finish
