#!/usr/bin/env bash
# VG-06 drift times. Lab VM only.
# Two experiments, damaged rules and a replaced bridge, each run three times.
# Repair stays enabled. The worst trial must meet detection, containment, and
# recovery. Packets that reached the gateway before containment are reported.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir" || exit 1
# shellcheck disable=SC1091
source "$dir/lib.sh"
image=debian:bookworm-slim
fails=0
pid=""
hit_pid=""
foreign_name=aic-drift-foreign
trials=3

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }
note() { echo "NOTE $*"; }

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
now_ms() { python3 -c 'import time; print(int(time.monotonic() * 1000))'; }
now_utc() { python3 -c 'from datetime import datetime, timezone; print(datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"))'; }
ms_since() {
  python3 -c '
from datetime import datetime
import sys
def parse(text):
    text = text.replace("Z", "+00:00")
    if "." in text:
        head, rest = text.split(".", 1)
        frac, tz = rest[:-6], rest[-6:]
        text = head + "." + (frac + "000000")[:6] + tz
    return datetime.fromisoformat(text)
print(int((parse(sys.argv[2]) - parse(sys.argv[1])).total_seconds() * 1000))
' "$1" "$2"
}
# watch_rule records detection and containment while the rule fault is open.
# Repair can release ENFORCED in a few hundred milliseconds, so this polls
# faster than the bash wait loop.
watch_rule() {
  local out="$1"
  python3 -c '
import sqlite3, subprocess, sys, time
db, inet, out, t0 = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
detect = contain = None
deadline = t0 + 15000
while int(time.monotonic() * 1000) < deadline:
    now = int(time.monotonic() * 1000)
    con = sqlite3.connect(db, timeout=1)
    rows = list(con.execute("SELECT state FROM quarantine_records WHERE reason = \"policy_drift\" AND detected_at != \"\""))
    con.close()
    if detect is None and any(state != "RELEASED" or True for state, in rows) and rows:
        # A new trial inserts new rows. Count rows whose state moved off empty.
        open_rows = [state for state, in rows if state != "RELEASED"]
        if open_rows:
            detect = now - t0
    enforced = [state for state, in rows if state == "ENFORCED"]
    kernel = subprocess.run(["nft", "list", "table", "inet", inet], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
    if contain is None and len(enforced) >= 2 and kernel:
        contain = now - t0
        open(out, "w").write("%s %s\n" % (detect if detect is not None else -1, contain))
        raise SystemExit(0)
    time.sleep(0.01)
open(out, "w").write("%s %s\n" % (detect if detect is not None else -1, contain if contain is not None else -1))
' "$db" "$FW_QUARANTINE_INET_TABLE" "$out" "$2"
}
stop_hits() {
  if [[ -n "$hit_pid" ]]; then
    kill "$hit_pid" 2>/dev/null || true
    wait "$hit_pid" 2>/dev/null || true
    hit_pid=""
  fi
}
stop_daemon() {
  stop_hits
  docker rm -f aic-drift-foreign-hit >/dev/null 2>&1 || true
  docker network rm "$foreign_name" >/dev/null 2>&1 || true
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
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17445 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >"$base/aicd.log" 2>&1 &
pid="$!"
until_sock() { test -S "$base/aic.sock"; }
n=40
while ((n-- > 0)); do
  until_sock && break
  sleep 0.5
done
if ! until_sock; then
  fail "VG-06 aicd did not listen for the drift time measurement"
  cat "$base/aicd.log" >&2 || true
  echo "drift-time: $fails failed"
  exit 1
fi
pass "VG-06 aicd listened for the drift time measurement"

ws="$(cli workspace create drift-time --idempotency-key dt-ws | awk '{print $1}')"
proj="$(cli project create drift-time --workspace "$ws" --idempotency-key dt-proj | awk '{print $1}')"
net="$(cli network create --project "$proj" --name main --profile INTERNAL --idempotency-key dt-net | awk '{print $1}')"
lone="$(cli network create --project "$proj" --name lone --profile INTERNAL --idempotency-key dt-lone | awk '{print $1}')"
if [[ -z "$proj" || -z "$net" || -z "$lone" ]]; then
  fail "VG-06 the drift time networks were not created"
  cat "$base/aicd.log" >&2 || true
  echo "drift-time: $fails failed"
  exit 1
fi

observed() { [[ "$(cli env get "$1" 2>/dev/null | awk 'NR==1 {print $4}')" == "$2" ]]; }
workload() { docker ps -q --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload"; }
running() { observed "$1" RUNNING && [[ "$(docker inspect -f '{{.State.Running}}' "$(workload "$1")" 2>/dev/null)" == true ]]; }
stopped() { observed "$1" STOPPED; }
make_env() {
  local name="$1" network="$2"
  local id
  id="$(cli env create "$name" --project "$proj" --idempotency-key "dt-$name" | awk '{print $1}')"
  cli env config "$name" --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key "dt-$name-cfg" >/dev/null
  cli network bind --project "$proj" --env "$id" --network "$network" --role SHARED >/dev/null
  echo "$id"
}
web="$(make_env web "$net")"
peer="$(make_env peer "$net")"
solo="$(make_env solo "$lone")"
cli env start web --project "$proj" --idempotency-key dt-start-web >/dev/null
cli env start peer --project "$proj" --idempotency-key dt-start-peer >/dev/null
cli env start solo --project "$proj" --idempotency-key dt-start-solo >/dev/null
n=120
while ((n-- > 0)); do
  running "$web" && running "$peer" && running "$solo" && break
  sleep 0.5
done
if running "$web" && running "$peer" && running "$solo"; then
  pass "VG-06 the connected environments started for the drift time measurement"
else
  fail "VG-06 the connected environments did not start for the drift time measurement"
  cli env get "$web" >&2 || true
  cli env get "$peer" >&2 || true
  cli env get "$solo" >&2 || true
  cat "$base/aicd.log" >&2 || true
  echo "drift-time: $fails failed"
  exit 1
fi

bridge_of() { sql "SELECT bridge_name FROM network_instances WHERE network_id = '$1' ORDER BY generation DESC LIMIT 1"; }
subnet_of() { sql "SELECT subnet FROM network_instances WHERE network_id = '$1' ORDER BY generation DESC LIMIT 1"; }
docker_id() { sql "SELECT docker_id FROM network_instances WHERE network_id = '$1' ORDER BY generation DESC LIMIT 1"; }
gateway_of() {
  python3 -c 'import ipaddress,sys; print(next(ipaddress.ip_network(sys.argv[1]).hosts()))' "$1"
}
quarantined() { [[ "$(sql "SELECT quarantined FROM network_resources WHERE id = '$1'")" == 1 ]]; }
open_reason() {
  sql "SELECT count(*) FROM quarantine_records WHERE resource_id = '$1' AND reason = '$2' AND state != 'RELEASED'"
}
enforced_reason() {
  sql "SELECT count(*) FROM quarantine_records WHERE resource_id = '$1' AND reason = '$2' AND state = 'ENFORCED'"
}
kernel_inet() { nft list table inet "$FW_QUARANTINE_INET_TABLE" >/dev/null 2>&1; }
kernel_bridge() { nft list table bridge "$FW_QUARANTINE_BRIDGE_TABLE" 2>/dev/null | grep -Fq "ibrname \"$1\""; }
in_chain="${FW_INET_CHAIN}_in"
terminal_drop() {
  nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -F 'comment "managed_terminal"' | grep -Fq drop
}
no_extra() { ! nft list chain inet "$FW_INET_TABLE" "$in_chain" | grep -Fq 'comment "extra"'; }
replace_terminal() {
  local handle subnet
  handle="$(nft -a list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | awk '/comment "managed_terminal"/ {print $NF; exit}')"
  subnet="$(subnet_of "$net")"
  nft replace rule inet "$FW_INET_TABLE" "$FW_INET_CHAIN" handle "$handle" ip saddr "$subnet" counter accept comment "managed_terminal"
}
# boot_in drops every managed-bridge frame on INPUT before managed_terminal.
# An accept at the head of that chain is what lets a gateway SYN arrive.
open_gateway() {
  nft insert rule inet "$FW_INET_TABLE" "$in_chain" counter accept comment \"extra\"
  replace_terminal
}

# A hit is a completed handshake or a refusal. Either one means the gateway saw
# the SYN. A drop or a timeout is not a hit.
hit_once() {
  local where="$1" gw="$2" out rc
  where="${where#docker:}"
  out="$(docker exec "$where" timeout 0.3 bash -c "echo >/dev/tcp/${gw}/22" 2>&1)"
  rc=$?
  [[ "$rc" == 0 ]] && return 0
  grep -Fq 'Connection refused' <<<"$out"
}
start_hits() {
  local where="$1" gw="$2" log="$3"
  : >"$log"
  (
    while true; do
      if hit_once "$where" "$gw"; then
        now_ms >>"$log"
      fi
    done
  ) &
  hit_pid="$!"
}
hits_between() {
  local log="$1" start="$2" end="$3"
  python3 -c '
import sys
start, end = int(sys.argv[2]), int(sys.argv[3])
n = 0
try:
    rows = open(sys.argv[1])
except FileNotFoundError:
    print(0)
    raise SystemExit
for line in rows:
    line = line.strip()
    if not line:
        continue
    t = int(line)
    if start <= t <= end:
        n += 1
print(n)
' "$log" "$start" "$end"
}
hits_after() {
  local log="$1" start="$2"
  python3 -c '
import sys
start = int(sys.argv[2])
n = 0
try:
    rows = open(sys.argv[1])
except FileNotFoundError:
    print(0)
    raise SystemExit
for line in rows:
    line = line.strip()
    if line and int(line) > start:
        n += 1
print(n)
' "$log" "$start"
}

wait_ms() {
  local limit="$1"
  shift
  local deadline=$(( $(now_ms) + limit ))
  while (( $(now_ms) < deadline )); do
    "$@" && return 0
    sleep 0.05
  done
  "$@"
}
remain_ms() {
  local start="$1" limit="$2"
  local left=$(( limit - ($(now_ms) - start) ))
  if (( left < 0 )); then
    echo 0
  else
    echo "$left"
  fi
}

# Worst observed times across the three trials of one experiment.
rule_detect=0 rule_contain=0 rule_recover=0 rule_packets=0
rule_detect_ok=1 rule_contain_ok=1 rule_recover_ok=1
rule_admit_ok=1 rule_start_ok=1 rule_quiet_ok=1
bridge_detect=0 bridge_contain=0 bridge_recover=0 bridge_packets=0
bridge_detect_ok=1 bridge_contain_ok=1 bridge_recover_ok=1
bridge_admit_ok=1 bridge_quiet_ok=1

worse() {
  local current="$1" candidate="$2"
  if (( candidate > current )); then
    echo "$candidate"
  else
    echo "$current"
  fi
}

web_wid="$(workload "$web")"
main_gw="$(gateway_of "$(subnet_of "$net")")"
rule_log="$base/rule-hits"
start_hits "$web_wid" "$main_gw" "$rule_log"

for trial in $(seq 1 "$trials"); do
  hold="hold$trial"
  hold_id="$(make_env "$hold" "$net")"
  if ! terminal_drop; then
    fail "VG-06 damaged rules trial $trial started without a managed_terminal drop"
    rule_detect_ok=0
    continue
  fi
  watch_out="$base/watch-$trial"
  rm -f "$watch_out"
  t0="$(now_ms)"
  t0_utc="$(now_utc)"
  watch_rule "$watch_out" "$t0" &
  watch_pid="$!"
  open_gateway

  detected() { [[ "$(sql "SELECT count(*) FROM quarantine_records WHERE reason = 'policy_drift' AND state != 'RELEASED'")" -ge 1 ]]; }
  recovered() {
    [[ "$(sql "SELECT count(*) FROM quarantine_records WHERE reason = 'policy_drift' AND state != 'RELEASED'")" == 0 ]] && terminal_drop && no_extra && ! quarantined "$net"
  }

  if wait_ms "$(remain_ms "$t0" 10000)" detected; then
    detect_ms=$(( $(now_ms) - t0 ))
  else
    detect_ms=10001
    rule_detect_ok=0
  fi
  rule_detect="$(worse "$rule_detect" "$detect_ms")"

  n=1500
  while ((n-- > 0)) && [[ ! -f "$watch_out" ]]; do
    sleep 0.01
  done
  contain_ms=-1
  if [[ -f "$watch_out" ]]; then
    contain_ms="$(awk '{print $2}' "$watch_out")"
  fi
  cli env start "$hold" --project "$proj" --idempotency-key "dt-start-$hold" >/dev/null || true
  wait "$watch_pid" 2>/dev/null || true
  if [[ "$contain_ms" -ge 0 && "$contain_ms" -le 15000 ]]; then
    contain_at=$(( t0 + contain_ms ))
  else
    contain_ms=15001
    contain_at="$(now_ms)"
  fi
  packets="$(hits_between "$rule_log" "$t0" "$contain_at")"
  rule_packets="$(worse "$rule_packets" "$packets")"

  admit_closed=0
  n=40
  while ((n-- > 0)); do
    if running "$hold_id" && quarantined "$net"; then
      break
    fi
    if quarantined "$net" && ! running "$hold_id"; then
      admit_closed=1
      break
    fi
    if ! quarantined "$net" && [[ "$(sql "SELECT count(*) FROM quarantine_records WHERE reason = 'policy_drift' AND state != 'RELEASED'")" == 0 ]]; then
      break
    fi
    sleep 0.05
  done
  if running "$hold_id" && quarantined "$net"; then
    rule_admit_ok=0
    fail "VG-06 damaged rules trial $trial admitted a connected start while recovery was unverified"
  elif [[ "$admit_closed" != 1 ]] && quarantined "$net"; then
    rule_admit_ok=0
    fail "VG-06 damaged rules trial $trial admitted a connected start while recovery was unverified"
  fi

  if wait_ms "$(remain_ms "$contain_at" 60000)" recovered; then
    recover_ms=$(( $(now_ms) - contain_at ))
  else
    recover_ms=60001
    rule_recover_ok=0
  fi
  # Prefer the stored stamps when the live poll missed a short ENFORCED window.
  verified="$(sql "SELECT verified_at FROM quarantine_records WHERE reason = 'policy_drift' AND verified_at != '' ORDER BY verified_at DESC LIMIT 1")"
  resolved="$(sql "SELECT resolved_at FROM quarantine_records WHERE reason = 'policy_drift' AND resolved_at != '' ORDER BY resolved_at DESC LIMIT 1")"
  if [[ -n "$verified" ]]; then
    stamp_contain="$(ms_since "$t0_utc" "$verified")"
    if [[ "$stamp_contain" -ge 0 && "$stamp_contain" -le 15000 ]]; then
      contain_ms="$stamp_contain"
    fi
  fi
  if [[ "$contain_ms" -ge 0 && "$contain_ms" -le 15000 ]]; then
    rule_contain="$(worse "$rule_contain" "$contain_ms")"
  else
    rule_contain_ok=0
    rule_contain="$(worse "$rule_contain" 15001)"
  fi
  if [[ -n "$verified" && -n "$resolved" ]]; then
    stamp_recover="$(ms_since "$verified" "$resolved")"
    if [[ "$stamp_recover" -ge 0 ]]; then
      recover_ms="$stamp_recover"
    fi
  fi
  rule_recover="$(worse "$rule_recover" "$recover_ms")"

  n=120
  while ((n-- > 0)); do
    running "$hold_id" && break
    sleep 0.5
  done
  if running "$hold_id"; then
    cli env stop "$hold" --project "$proj" --idempotency-key "dt-stop-$hold" >/dev/null || true
  else
    rule_start_ok=0
    fail "VG-06 damaged rules trial $trial did not start a connected environment after recovery"
  fi

  sleep 0.5
  after="$(hits_after "$rule_log" "$contain_at")"
  if [[ "$after" != 0 ]] || hit_once "$web_wid" "$main_gw"; then
    rule_quiet_ok=0
    fail "VG-06 damaged rules trial $trial passed a gateway packet after containment"
  fi
  note "VG-06 damaged rules trial $trial detect=${detect_ms}ms contain=${contain_ms}ms recover=${recover_ms}ms packets=${packets}"
done
stop_hits

if [[ "$rule_detect_ok" == 1 && "$rule_detect" -le 10000 ]]; then
  pass "VG-06 damaged rules were detected within 10 seconds"
else
  fail "VG-06 damaged rules detection worst=${rule_detect}ms"
fi
if [[ "$rule_contain_ok" == 1 && "$rule_contain" -le 15000 ]]; then
  pass "VG-06 damaged rules were contained within 15 seconds"
else
  fail "VG-06 damaged rules containment worst=${rule_contain}ms"
fi
if [[ "$rule_admit_ok" == 1 ]]; then
  pass "VG-06 a connected start stayed closed after damaged-rule containment"
else
  fail "VG-06 a connected start was admitted after damaged-rule containment"
fi
if [[ "$rule_recover_ok" == 1 && "$rule_recover" -le 60000 ]]; then
  pass "VG-06 damaged rules recovered within 60 seconds"
else
  fail "VG-06 damaged rules recovery worst=${rule_recover}ms"
fi
if [[ "$rule_start_ok" == 1 ]]; then
  pass "VG-06 a connected start worked after damaged-rule recovery"
else
  fail "VG-06 a connected start failed after damaged-rule recovery"
fi
if [[ "$rule_quiet_ok" == 1 ]]; then
  pass "VG-06 no gateway packet passed after damaged-rule containment"
else
  fail "VG-06 a gateway packet passed after damaged-rule containment"
fi
note "VG-06 damaged rules worst detect=${rule_detect}ms contain=${rule_contain}ms recover=${rule_recover}ms packets=${rule_packets}"

cli env stop solo --project "$proj" --idempotency-key dt-stop-solo >/dev/null
n=120
while ((n-- > 0)); do
  stopped "$solo" && break
  sleep 0.5
done
if ! stopped "$solo"; then
  fail "VG-06 the lone environment did not stop before the bridge replacement"
  echo "drift-time: $fails failed"
  exit 1
fi

for trial in $(seq 1 "$trials"); do
  lone_docker="$(docker_id "$lone")"
  lone_subnet="$(subnet_of "$lone")"
  lone_bridge="$(bridge_of "$lone")"
  lone_gw="$(gateway_of "$lone_subnet")"
  docker network rm "$lone_docker" >/dev/null
  if ! docker network create --driver bridge --subnet "$lone_subnet" --opt "com.docker.network.bridge.name=$lone_bridge" "$foreign_name" >/dev/null; then
    fail "VG-06 replaced bridge trial $trial did not create the foreign network"
    bridge_detect_ok=0
    continue
  fi
  t0="$(now_ms)"
  docker rm -f aic-drift-foreign-hit >/dev/null 2>&1 || true
  docker run -d --name aic-drift-foreign-hit --network "$foreign_name" "$image" sleep 3600 >/dev/null
  bridge_log="$base/bridge-hits-$trial"
  start_hits "docker:aic-drift-foreign-hit" "$lone_gw" "$bridge_log"

  detected() { [[ "$(open_reason "$lone" drift)" -ge 1 ]]; }
  contained() { [[ "$(enforced_reason "$lone" drift)" == 1 ]] && kernel_bridge "$lone_bridge"; }
  held() { [[ "$(enforced_reason "$lone" drift)" == 1 ]] && quarantined "$lone" && docker network inspect "$foreign_name" >/dev/null; }

  if wait_ms "$(remain_ms "$t0" 10000)" detected; then
    detect_ms=$(( $(now_ms) - t0 ))
  else
    detect_ms=10001
    bridge_detect_ok=0
  fi
  bridge_detect="$(worse "$bridge_detect" "$detect_ms")"

  if wait_ms "$(remain_ms "$t0" 15000)" contained; then
    contain_ms=$(( $(now_ms) - t0 ))
    contain_at="$(now_ms)"
  else
    contain_ms=15001
    contain_at="$(now_ms)"
    bridge_contain_ok=0
  fi
  bridge_contain="$(worse "$bridge_contain" "$contain_ms")"
  packets="$(hits_between "$bridge_log" "$t0" "$contain_at")"
  bridge_packets="$(worse "$bridge_packets" "$packets")"

  cli env start solo --project "$proj" --idempotency-key "dt-start-solo-$trial" >/dev/null || true
  if quarantined "$lone" && ! running "$solo"; then
    :
  else
    bridge_admit_ok=0
    fail "VG-06 replaced bridge trial $trial admitted a connected start while the bridge stayed quarantined"
  fi

  # Remaining quarantined is the passing recovery outcome. Wait the window,
  # then require the block is still there.
  recover_deadline=$(( contain_at + 60000 ))
  while (( $(now_ms) < recover_deadline )); do
    sleep 0.2
  done
  recover_ms=$(( $(now_ms) - contain_at ))
  bridge_recover="$(worse "$bridge_recover" "$recover_ms")"
  if held; then
    :
  else
    bridge_recover_ok=0
    fail "VG-06 replaced bridge trial $trial did not stay quarantined through recovery"
  fi

  sleep 0.5
  after="$(hits_after "$bridge_log" "$contain_at")"
  if [[ "$after" != 0 ]] || hit_once "docker:aic-drift-foreign-hit" "$lone_gw"; then
    bridge_quiet_ok=0
    fail "VG-06 replaced bridge trial $trial passed a gateway packet after containment"
  fi
  note "VG-06 replaced bridge trial $trial detect=${detect_ms}ms contain=${contain_ms}ms recover=${recover_ms}ms packets=${packets}"

  stop_hits
  docker rm -f aic-drift-foreign-hit >/dev/null 2>&1 || true
  docker network rm "$foreign_name" >/dev/null
  if ! cli network recover "$lone" --idempotency-key "dt-recover-$trial" >/tmp/aic-drift-time-recover.out 2>&1; then
    fail "VG-06 replaced bridge trial $trial cleanup recover failed"
    cat /tmp/aic-drift-time-recover.out >&2 || true
    cat "$base/aicd.log" >&2 || true
    break
  fi
  n=80
  while ((n-- > 0)); do
    quarantined "$lone" || break
    sleep 0.25
  done
  if quarantined "$lone"; then
    fail "VG-06 replaced bridge trial $trial cleanup left the quarantine"
    break
  fi
  if (( trial < trials )); then
    cli env start solo --project "$proj" --idempotency-key "dt-restart-solo-$trial" >/dev/null
    n=120
    while ((n-- > 0)); do
      running "$solo" && break
      sleep 0.5
    done
    cli env stop solo --project "$proj" --idempotency-key "dt-restop-solo-$trial" >/dev/null
    n=120
    while ((n-- > 0)); do
      stopped "$solo" && break
      sleep 0.5
    done
  fi
done

if [[ "$bridge_detect_ok" == 1 && "$bridge_detect" -le 10000 ]]; then
  pass "VG-06 a replaced bridge was detected within 10 seconds"
else
  fail "VG-06 replaced bridge detection worst=${bridge_detect}ms"
fi
if [[ "$bridge_contain_ok" == 1 && "$bridge_contain" -le 15000 ]]; then
  pass "VG-06 a replaced bridge was contained within 15 seconds"
else
  fail "VG-06 replaced bridge containment worst=${bridge_contain}ms"
fi
if [[ "$bridge_recover_ok" == 1 ]]; then
  pass "VG-06 a replaced bridge stayed quarantined through recovery"
else
  fail "VG-06 a replaced bridge did not stay quarantined through recovery"
fi
if [[ "$bridge_admit_ok" == 1 ]]; then
  pass "VG-06 a connected start stayed closed while the replaced bridge stayed quarantined"
else
  fail "VG-06 a connected start was admitted while the replaced bridge stayed quarantined"
fi
if [[ "$bridge_quiet_ok" == 1 ]]; then
  pass "VG-06 no gateway packet passed after replaced-bridge containment"
else
  fail "VG-06 a gateway packet passed after replaced-bridge containment"
fi
note "VG-06 replaced bridge worst detect=${bridge_detect}ms contain=${bridge_contain}ms recover=${bridge_recover}ms packets=${bridge_packets}"

echo "drift-time: $fails failed"
[[ "$fails" == 0 ]]
