#!/usr/bin/env bash
# VG-06 drift containment. Lab VM only. The timed measurement is a later suite.
# Damaged rules are held unrepaired while the barrier is closed, so the block
# can be read. A missing bridge stays blocked.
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

if "$dir/aicd" --socket "$base/missing.sock" --db "$base/missing.db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17445 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" --drift-interval 8s >/tmp/aic-drift-bad.log 2>&1; then
  fail "VG-06 drift settings that miss the 10 second limit were accepted"
else
  pass "VG-06 drift settings that miss the 10 second limit are refused"
fi

"$dir/aicd" --socket "$base/aic.sock" --db "$db" --migrations "$dir/migrations" \
  --launcher "$dir/aic-launcher" --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
  --job-uid 65534 --job-gid 65534 --sidecar "$dir/aic-sidecar" --sidecar-image "$image" \
  --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
  --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 17445 --ca-dir "$base/ca" \
  --storage-root "$base/storage" --import-root "$base/import" --git-clone-timeout 60s \
  "${LAB_ARGS[@]}" >"$base/aicd.log" 2>&1 &
pid="$!"
if ! until_true 20 test -S "$base/aic.sock"; then
  fail "VG-06 aicd did not listen"
  cat "$base/aicd.log" >&2 || true
  echo "drift: $fails failed"
  exit 1
fi
pass "VG-06 aicd listened with the drift settings"

ws="$(cli workspace create drift --idempotency-key drift-ws | awk '{print $1}')"
proj="$(cli project create drift --workspace "$ws" --idempotency-key drift-proj | awk '{print $1}')"
net="$(cli network create --project "$proj" --name main --profile INTERNAL --idempotency-key drift-net | awk '{print $1}')"
lone="$(cli network create --project "$proj" --name lone --profile INTERNAL --idempotency-key drift-lone | awk '{print $1}')"
if [[ -z "$proj" || -z "$net" || -z "$lone" ]]; then
  fail "VG-06 the networks were not created"
  cat "$base/aicd.log" >&2 || true
  echo "drift: $fails failed"
  exit 1
fi

start_one() {
  local name="$1"
  local id
  id="$(cli env create "$name" --project "$proj" --idempotency-key "drift-$name" | awk '{print $1}')"
  cli env config "$name" --project "$proj" --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key "drift-$name-cfg" >/dev/null
  cli network bind --project "$proj" --env "$id" --network "$net" --role SHARED >/dev/null
  cli env start "$name" --project "$proj" --idempotency-key "drift-start-$name" >/dev/null
  echo "$id"
}
web="$(start_one web)"
peer="$(start_one peer)"
observed() { [[ "$(cli env get "$1" 2>/dev/null | awk 'NR==1 {print $4}')" == RUNNING ]]; }
workload() { docker ps -q --filter "label=aic.environment_id=$1" --filter "label=aic.role=workload"; }
running() { observed "$1" && [[ "$(docker inspect -f '{{.State.Running}}' "$(workload "$1")" 2>/dev/null)" == true ]]; }
if until_true 60 running "$web" && until_true 60 running "$peer"; then
  pass "VG-06 the connected environments started"
else
  fail "VG-06 the connected environments did not start"
  cli env get "$web" >&2 || true
  cli env get "$peer" >&2 || true
  cat "$base/aicd.log" >&2 || true
fi

close_barrier() { sql "UPDATE maintenance_barrier SET closed = 1 WHERE id = 1" >/dev/null; }
open_barrier() { sql "UPDATE maintenance_barrier SET closed = 0 WHERE id = 1" >/dev/null; }
open_faults() { sql "SELECT count(*) FROM quarantine_records WHERE reason = 'policy_drift' AND state != 'RELEASED'"; }
enforced_faults() { sql "SELECT count(*) FROM quarantine_records WHERE reason = 'policy_drift' AND state = 'ENFORCED'"; }
blocked_rules() {
  [[ "$(enforced_faults)" -ge 2 ]] && nft list table inet "$FW_QUARANTINE_INET_TABLE" >/dev/null 2>&1
}
rules_repaired() {
  [[ "$(open_faults)" == 0 ]] && nft list table inet "$FW_INET_TABLE" >/dev/null 2>&1
}
has_extra() { nft list table inet "$FW_INET_TABLE" | grep -Fq 'comment "extra"'; }
no_extra() { ! has_extra; }
has_terminal() { nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -Fq 'comment "managed_terminal"'; }
terminal_accept() { nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -F 'comment "managed_terminal"' | grep -Fq accept; }
terminal_drop() { nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -F 'comment "managed_terminal"' | grep -Fq drop; }
priority_changed() { nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -Fq 'priority filter - 9'; }
priority_restored() { nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -Fq 'priority filter - 10'; }
tables_present() {
  nft list table inet "$FW_INET_TABLE" >/dev/null 2>&1 && nft list table bridge "$FW_BRIDGE_TABLE" >/dev/null 2>&1
}

add_extra() { nft add rule inet "$FW_INET_TABLE" "$FW_INET_CHAIN" counter accept comment \"extra\"; }

# hold_repair closes the barrier, applies the damage, and waits until every
# managed network is blocked and the damage is still in the kernel.
hold_repair() {
  local name="$1"
  shift
  close_barrier
  "$@"
  if until_true 15 blocked_rules; then
    pass "VG-06 $name blocked every managed network"
  else
    fail "VG-06 $name did not block every managed network"
    sql "SELECT resource_id, reason, state FROM quarantine_records" >&2 || true
  fi
}

finish_repair() {
  local name="$1"
  shift
  open_barrier
  if until_true 20 rules_repaired && "$@"; then
    pass "VG-06 $name was repaired"
  else
    fail "VG-06 $name was not repaired"
    nft list table inet "$FW_INET_TABLE" >&2 || true
  fi
}

# Added accept. Coverage of the required rules would miss this.
hold_repair "an added accept" add_extra
check "VG-06 an added accept stayed while repair waited" has_extra
finish_repair "an added accept" no_extra

# Deleted rule.
delete_terminal() {
  local handle
  while handle="$(nft -a list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | awk '/comment "managed_terminal"/ {print $NF; exit}')" && [[ -n "$handle" ]]; do
    nft delete rule inet "$FW_INET_TABLE" "$FW_INET_CHAIN" handle "$handle"
  done
}
missing_terminal() { ! nft list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | grep -Fq 'comment "managed_terminal"'; }
hold_repair "a deleted rule" delete_terminal
check "VG-06 a deleted rule stayed gone while repair waited" missing_terminal
finish_repair "a deleted rule" has_terminal

# Replaced rule.
replace_terminal() {
  local handle subnet
  handle="$(nft -a list chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" | awk '/comment "managed_terminal"/ {print $NF; exit}')"
  subnet="$(sql "SELECT subnet FROM network_instances WHERE network_id = '$net'")"
  nft replace rule inet "$FW_INET_TABLE" "$FW_INET_CHAIN" handle "$handle" ip saddr "$subnet" counter accept comment "managed_terminal"
}
hold_repair "a replaced rule" replace_terminal
check "VG-06 a replaced rule stayed while repair waited" terminal_accept
finish_repair "a replaced rule" terminal_drop

# Changed chain priority.
change_priority() {
  nft delete chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN"
  nft add chain inet "$FW_INET_TABLE" "$FW_INET_CHAIN" "{ type filter hook forward priority filter - 9; policy accept; }"
}
hold_repair "a changed chain priority" change_priority
check "VG-06 a changed chain priority stayed while repair waited" priority_changed
finish_repair "a changed chain priority" priority_restored

# Deleted operational tables.
drop_tables() {
  nft delete table inet "$FW_INET_TABLE"
  nft delete table bridge "$FW_BRIDGE_TABLE"
}
hold_repair "deleted operational tables" drop_tables
finish_repair "deleted operational tables" tables_present

# A missing bridge blocks only that network.
docker network rm "$(sql "SELECT docker_id FROM network_instances WHERE network_id = '$lone'")" >/dev/null
enforced() { [[ "$(sql "SELECT state FROM quarantine_records WHERE resource_id = '$lone' AND reason = 'drift'")" == ENFORCED ]]; }
kernel_blocked() { nft list table bridge "$FW_QUARANTINE_BRIDGE_TABLE" 2>/dev/null | grep -Fq 'comment "q_l2"'; }
check "VG-06 a missing bridge is quarantined" until_true 15 enforced
check "VG-06 a missing bridge is blocked in the kernel" until_true 15 kernel_blocked
check "VG-06 only the missing bridge is quarantined" \
  test "$(sql "SELECT count(*) FROM quarantine_records WHERE state != 'RELEASED' AND resource_id != '$lone'")" = 0

# Two incidents: damaged rules while one bridge is already gone.
hold_repair "damaged rules beside a missing bridge" add_extra
check "VG-06 the missing bridge stayed quarantined during the rule fault" enforced
finish_repair "damaged rules beside a missing bridge" no_extra
check "VG-06 the missing bridge stayed quarantined after the rule repair" enforced

nft delete table inet "$FW_QUARANTINE_INET_TABLE"
nft delete table bridge "$FW_QUARANTINE_BRIDGE_TABLE"
check "VG-06 a deleted quarantine table is put back" until_true 15 kernel_blocked
check "VG-06 the restored quarantine is in the kernel" kernel_blocked
check "VG-06 the missing bridge stayed quarantined after the table was restored" enforced

echo "drift: $fails failed"
[[ "$fails" == 0 ]]
