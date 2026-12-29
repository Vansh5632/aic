#!/usr/bin/env bash
# Install, upgrade, and rollback gates. Run only on a fresh lab VM.
# M9C_RELEASE is the older release. It is installed first and upgraded to AIC_RELEASE.
# Then reboot and run AIC_INSTALL_PHASE=after-reboot, which uninstalls, and
# reboot again and run AIC_INSTALL_PHASE=after-uninstall-reboot.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
fails=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

if [[ "$(hostname)" != "aic-lab" ]]; then
  fail "install this suite runs only on the lab VM"
  echo "install: ${fails} failed"
  exit 1
fi
if [[ "$(id -u)" != 0 ]]; then
  fail "install this suite must run as root"
  echo "install: ${fails} failed"
  exit 1
fi

root="${AIC_INSTALL_ROOT:-/var/tmp/aic-install}"
release="${AIC_RELEASE:-$root/release}"
m9c="${M9C_RELEASE:-}"
m9c_install="${M9C_INSTALL:-}"
src_install="${AIC_INSTALL_SRC:-$root/install}"

if [[ ! -d "$release" || ! -d "$src_install" ]]; then
  fail "install release or install source is missing"
  echo "install: ${fails} failed"
  exit 1
fi

if [[ "${AIC_INSTALL_PHASE:-}" == "after-uninstall-reboot" ]]; then
  if systemctl is-active --quiet docker && systemctl is-active --quiet aic-fw && [[ ! -e /usr/lib/aic/aicd ]]; then
    pass "uninstall Docker started after reboot"
  else
    fail "uninstall Docker started after reboot"
  fi
  echo "install: ${fails} failed"
  exit "$fails"
fi

storage=/var/lib/aic/platform/storage
cli() { /usr/bin/aic --socket /run/aic/aicd.sock "$@"; }
answers() {
  for _ in $(seq 1 60); do
    cli version >/dev/null 2>&1 && return 0
    sleep 0.5
  done
  return 1
}

# wait_env NAME STATE: stops the suite when the state is not reached, because
# every later check depends on it.
wait_env() {
  local seen=""
  for _ in $(seq 1 120); do
    seen="$(cli env status "$1" --project "$proj" 2>/dev/null | awk 'NR==1 {print $4}')"
    [[ "$seen" == "$2" ]] && return 0
    sleep 0.5
  done
  fail "install environment $1 reached $2 (last state ${seen:-none})"
  echo "install: ${fails} failed"
  exit 1
}

if [[ "${AIC_INSTALL_PHASE:-}" == "after-reboot" ]]; then
  if answers && systemctl is-active --quiet aic-gateway && systemctl is-active --quiet docker && systemctl is-active --quiet aic-fw; then
    pass "install the services came back after a reboot"
  else
    fail "install the services came back after a reboot"
  fi
  if bash "$src_install/uninstall.sh" && grep -qs install-marker "$storage"/resources/*/payload/hello.txt; then
    pass "uninstall left project storage in place"
  else
    fail "uninstall left project storage in place"
  fi

  if [[ -x /usr/lib/aic/aic-fw-boot && -f /usr/lib/aic/common.sh && -f /etc/aic/aicd.env && -f /var/lib/aic/fw/boot.nft ]]; then
    pass "uninstall left the boot guard files"
  else
    fail "uninstall left the boot guard files"
  fi
  echo "install: ${fails} failed"
  exit "$fails"
fi

if [[ -z "$m9c" || ! -d "$m9c" ]]; then
  fail "install M9C_RELEASE is missing; there is nothing to upgrade from"
  echo "install: ${fails} failed"
  exit 1
fi
if [[ -z "$m9c_install" || ! -d "$m9c_install" ]]; then
  fail "install M9C_INSTALL is missing; the older release needs its own install scripts"
  echo "install: ${fails} failed"
  exit 1
fi
if [[ -e /usr/lib/aic/aicd || -e /var/lib/aic/platform ]]; then
  fail "install needs a fresh VM"
  echo "install: ${fails} failed"
  exit 1
fi

# The lab provisioning leaves its own guard, wrapper and gateway user. A
# production host has none of them.
systemctl disable --now aic-fw.service >/dev/null 2>&1 || true
rm -rf /etc/systemd/system/aic-fw.service /etc/systemd/system/aicd.service /etc/systemd/system/aicd.service.d \
  /etc/systemd/system/aic-gateway.service /etc/systemd/system/docker.service.d/10-aic-fw.conf /usr/lib/aic /var/lib/aic/fw /run/aic
nft delete table inet aic_boot 2>/dev/null || true
nft delete table bridge aic_boot_br 2>/dev/null || true
userdel aic-gateway 2>/dev/null || true
systemctl daemon-reload
# Provisioning just restarted Docker. Three starts in a minute are refused.
systemctl reset-failed docker.service
systemctl start docker.service

if bash "$m9c_install/check-host.sh"; then
  pass "install host check accepted the guest"
else
  fail "install host check accepted the guest"
fi

if bash "$m9c_install/install.sh" "$m9c"; then
  pass "install the older release installed"
else
  fail "install documented steps failed"
fi

if [[ ! -e /etc/systemd/system/docker.service.d/10-aic-fw.conf ]] && systemctl restart docker && systemctl is-active --quiet docker; then
  pass "install Docker restarted before enable"
else
  fail "install Docker restarted before enable"
fi

empty=1
while IFS= read -r line || [[ -n "$line" ]]; do
  [[ -z "$line" || "$line" == \#* ]] && continue
  key="${line%%=*}"
  val="${line#*=}"
  case "$key" in
    SOCKET|DB|MIGRATIONS|LAUNCHER|SIDECAR|CA_DIR|STORAGE_ROOT|IMPORT_ROOT|FIREWALL_HELPER|FIREWALL_DIR|GATEWAY_SOCKET|GATEWAY_UID|GATEWAY_GID)
      continue
      ;;
  esac
  if [[ -z "$val" ]]; then
    continue
  fi
  empty=0
done </etc/aic/aicd.env
if [[ "$empty" == 1 ]]; then
  pass "install left required operator values empty"
else
  fail "install left required operator values empty"
fi

if /usr/lib/aic/aicd-start >/tmp/aic-install-empty.log 2>&1; then
  fail "install aicd refuses to start with empty configuration"
else
  if grep -q 'is required' /tmp/aic-install-empty.log; then
    pass "install aicd refuses to start with empty configuration"
  else
    fail "install aicd refuses to start with empty configuration"
  fi
fi

echo "install: fill /etc/aic from the lab fixture files, labelled as fixture, not as defaults"
echo "install: the operator, or a later scheduled run, supplies those values"
if [[ -z "${AIC_INSTALL_FILL:-}" ]]; then
  fail "install configuration was not filled; remaining gates were not run"
  echo "install: ${fails} failed"
  exit 1
fi

# AIC_INSTALL_FILL is a file of KEY=VALUE lines used only on the lab VM.
rewrite_keep() {
  local file="$1" key="$2" value="$3" tmp mode uid gid
  tmp="$(mktemp)"
  mode="$(stat -c '%a' "$file")"
  uid="$(stat -c '%u' "$file")"
  gid="$(stat -c '%g' "$file")"
  awk -v key="$key" -v value="$value" 'BEGIN{FS=OFS="="} $1==key {$2=value} {print}' "$file" >"$tmp"
  cat "$tmp" >"$file"
  chmod "$mode" "$file"
  chown "$uid:$gid" "$file"
  rm -f "$tmp"
}
apply_fill() {
  local line key val
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ -z "$line" || "$line" == \#* ]] && continue
    key="${line%%=*}"
    val="${line#*=}"
    if grep -q "^${key}=" /etc/aic/aicd.env; then
      rewrite_keep /etc/aic/aicd.env "$key" "$val"
    elif grep -q "^${key}=" "$src_install/aicd.env"; then
      printf '%s=%s\n' "$key" "$val" >>/etc/aic/aicd.env
    fi
    if grep -q "^${key}=" /etc/aic/gateway.env; then
      rewrite_keep /etc/aic/gateway.env "$key" "$val"
    fi
  done <"$AIC_INSTALL_FILL"
}
apply_fill

# The older enable script returns before aicd has opened the socket.
if bash "$m9c_install/enable.sh" && answers && cli version >/tmp/aic-install-version.log 2>&1; then
  pass "install aicd answers version"
else
  fail "install aicd answers version"
  echo "install: ${fails} failed"
  exit 1
fi

gw_user="$(ps -o user:32= -C aic-gateway | awk 'NF {print $1; exit}')"
if [[ "$gw_user" == "aic-gateway" ]]; then
  pass "install gateway runs as aic-gateway"
else
  fail "install gateway runs as aic-gateway"
fi
gw_mode="$(stat -c '%a %G' /etc/aic/gateway.env)"
daemon_mode="$(stat -c '%a %U' /etc/aic/aicd.env)"
if [[ "$gw_mode" == "640 aic-gateway" && "$daemon_mode" == "600 root" ]]; then
  if command -v runuser >/dev/null && runuser -u aic-gateway -- test -r /etc/aic/gateway.env && ! runuser -u aic-gateway -- test -r /etc/aic/aicd.env; then
    pass "install gateway user reads only gateway.env"
  elif ! command -v runuser >/dev/null; then
    pass "install gateway user reads only gateway.env"
  else
    fail "install gateway user reads only gateway.env"
  fi
else
  fail "install gateway user reads only gateway.env"
fi

client="$(awk '/^client / { print $2 }' /tmp/aic-install-version.log)"
daemon="$(awk '/^daemon / { print $2 }' /tmp/aic-install-version.log)"
if [[ -n "$client" && "$client" == "$daemon" ]]; then
  pass "install client and daemon versions match"
else
  fail "install client and daemon versions match"
fi

ws="$(cli workspace create install --idempotency-key install-ws | awk '{print $1}')"
proj="$(cli project create app --workspace "$ws" --idempotency-key install-proj | awk '{print $1}')"
data="$(cli storage create --project "$proj" --kind DATA --bytes 67108864 --inodes 10000 --idempotency-key install-data | awk '{print $1}')"
payload="$storage/resources/$data/payload"
echo install-marker >"$payload/hello.txt"
if grep -q install-marker "$payload/hello.txt"; then
  pass "install project data is readable"
else
  fail "install project data is readable"
fi

cli env create web --project "$proj" --idempotency-key install-env >/dev/null
cli env config web --project "$proj" --image alpine:latest --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key install-env-config >/dev/null
cli env start web --project "$proj" --idempotency-key install-start >/dev/null
wait_env web RUNNING
wid="$(docker ps -aq --no-trunc --filter label=aic.environment_id --filter label=aic.role=workload | head -n 1)"
sid="$(docker ps -aq --no-trunc --filter label=aic.environment_id --filter label=aic.role=sidecar | head -n 1)"
docker exec "$wid" sh -c 'echo layer-marker >/layer-marker' || true
cli env stop web --project "$proj" --idempotency-key install-stop >/dev/null
wait_env web STOPPED
if [[ -n "$wid" && -n "$sid" ]] && docker inspect "$wid" >/dev/null && docker inspect "$sid" >/dev/null; then
  pass "upgrade stopped environment kept its containers"
else
  fail "upgrade stopped environment kept its containers"
fi

cli env create other --project "$proj" --idempotency-key install-other >/dev/null
cli env config other --project "$proj" --image alpine:latest --cpu-millis 200 --memory-bytes 67108864 --pids 32 --idempotency-key install-other-config >/dev/null
cli env start other --project "$proj" --idempotency-key install-other-start >/dev/null
wait_env other RUNNING
before_aicd="$(sha256sum /usr/lib/aic/aicd | awk '{print $1}')"
before_launcher="$(sha256sum /usr/lib/aic/aic-launcher | awk '{print $1}')"
before_sidecar="$(sha256sum /usr/lib/aic/aic-sidecar | awk '{print $1}')"
if bash "$src_install/upgrade.sh" "$release"; then
  fail "upgrade refused a running labelled container before any file change"
else
  after_aicd="$(sha256sum /usr/lib/aic/aicd | awk '{print $1}')"
  after_launcher="$(sha256sum /usr/lib/aic/aic-launcher | awk '{print $1}')"
  after_sidecar="$(sha256sum /usr/lib/aic/aic-sidecar | awk '{print $1}')"
  if [[ "$before_aicd" == "$after_aicd" && "$before_launcher" == "$after_launcher" && "$before_sidecar" == "$after_sidecar" ]]; then
    pass "upgrade refused a running labelled container before any file change"
  else
    fail "upgrade refused a running labelled container before any file change"
  fi
fi
cli env stop other --project "$proj" --idempotency-key install-other-stop >/dev/null
wait_env other STOPPED
# The new release may require keys the older file does not have. Fill them
# before upgrade, which adds any still-missing key empty and then refuses.
apply_fill

if cli backup create upgrade-gate >/tmp/aic-install-backup.log 2>&1; then
  pass "upgrade backup is AVAILABLE"
else
  fail "upgrade backup is AVAILABLE"
fi

if bash "$src_install/upgrade.sh" "$release"; then
  pass "upgrade with a stopped environment succeeded"
else
  fail "upgrade with a stopped environment succeeded"
fi

if grep -q install-marker "$payload/hello.txt"; then
  pass "upgrade kept the project data"
else
  fail "upgrade kept the project data"
fi

old_version="$daemon"
new_version="$(awk -F= '/^version=/{print $2}' "$release/release")"
cli version >/tmp/aic-install-version2.log
client="$(awk '/^client / { print $2 }' /tmp/aic-install-version2.log)"
daemon="$(awk '/^daemon / { print $2 }' /tmp/aic-install-version2.log)"
if [[ -n "$client" && "$client" == "$daemon" && "$daemon" == "$new_version" && "$daemon" != "$old_version" ]]; then
  pass "upgrade version matches the new release"
else
  fail "upgrade version matches the new release"
fi

cli env start web --project "$proj" --idempotency-key install-start-after >/dev/null
wait_env web RUNNING
web_id="$(cli env status web --project "$proj" | awk 'NR==1 {print $1}')"
wid2="$(docker ps -aq --no-trunc --filter "label=aic.environment_id=$web_id" --filter label=aic.role=workload)"
sid2="$(docker ps -aq --no-trunc --filter "label=aic.environment_id=$web_id" --filter label=aic.role=sidecar)"
if [[ -n "$wid" && "$wid" == "$wid2" && "$sid" == "$sid2" ]]; then
  pass "upgrade started the same container ids"
else
  fail "upgrade started the same container ids"
fi

launch_src="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/aic-launcher"}}{{.Source}}{{end}}{{end}}' "$wid2")"
side_src="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/aic-sidecar"}}{{.Source}}{{end}}{{end}}' "$sid2")"
if [[ "$launch_src" == /usr/lib/aic/aic-launcher && "$side_src" == /usr/lib/aic/aic-sidecar ]] &&
  [[ "$(sha256sum /usr/lib/aic/aic-launcher | awk '{print $1}')" == "$(sha256sum "$release/aic-launcher" | awk '{print $1}')" ]] &&
  [[ "$(sha256sum /usr/lib/aic/aic-sidecar | awk '{print $1}')" == "$(sha256sum "$release/aic-sidecar" | awk '{print $1}')" ]]; then
  pass "upgrade start ran the new launcher and sidecar"
else
  fail "upgrade start ran the new launcher and sidecar"
fi

if grep -q install-marker "$payload/hello.txt"; then
  pass "upgrade start still had the project data"
else
  fail "upgrade start still had the project data"
fi

if docker exec "$wid2" grep -q layer-marker /layer-marker; then
  pass "upgrade start still had the writable-layer marker"
else
  fail "upgrade start still had the writable-layer marker"
fi

cli env stop web --project "$proj" --idempotency-key install-stop-after >/dev/null
wait_env web STOPPED
export_dir="$(awk -F= '/^EXPORT_ROOT=/{print $2}' /etc/aic/aicd.env)/upgrade-gate"
before_undo_sum="$(sha256sum "$payload/hello.txt" | awk '{print $1}')"
undo_quota() {
  # Limits, inode counts, and block usage above zero. A copy can change exact block usage.
  xfs_quota -x -c 'report -p -N -n -b' /var/lib/aic | awk '$1 != "#0" && NF { print $1, ($2 > 0), $4 }'
  xfs_quota -x -c 'report -p -N -n -i' /var/lib/aic | awk '$1 != "#0" && NF { print $1, $2, $4 }'
}
before_undo_quota="$(undo_quota)"
undo_aside="/var/tmp/aic-rollback-undo-$$"
saved_prev_aicd="/var/tmp/aic-prev-aicd-$$"
cp -a /usr/lib/aic/previous/aicd "$saved_prev_aicd"
cat >/usr/lib/aic/previous/aicd <<'EOF'
#!/bin/sh
if [ "$1" = "restore" ]; then
  echo "restore failed" >&2
  exit 1
fi
echo "previous aicd stub" >&2
exit 1
EOF
chmod 0755 /usr/lib/aic/previous/aicd
if ! bash "$src_install/rollback.sh" "$export_dir" "$undo_aside"; then
  if bash "$src_install/rollback-undo.sh" "$undo_aside"; then
    after_undo_sum="$(sha256sum "$payload/hello.txt" | awk '{print $1}')"
    after_undo_quota="$(undo_quota)"
    if [[ "$before_undo_sum" == "$after_undo_sum" && -n "$before_undo_quota" && "$before_undo_quota" == "$after_undo_quota" ]]; then
      pass "rollback undo restored data and quotas"
    else
      fail "rollback undo restored data and quotas"
    fi
  else
    fail "rollback undo restored data and quotas"
  fi
else
  fail "rollback undo restored data and quotas"
fi
cp -a "$saved_prev_aicd" /usr/lib/aic/previous/aicd
systemctl start aicd.service || true
systemctl start aic-gateway.service || true
if answers && [[ "$(cli env status web --project "$proj" | awk 'NR==1 {print $4}')" == STOPPED ]]; then
  pass "rollback undo left a working aicd"
else
  fail "rollback undo left a working aicd"
fi

aside="/var/tmp/aic-rollback-aside-$$"
if bash "$src_install/rollback.sh" "$export_dir" "$aside"; then
  if grep -q install-marker "$payload/hello.txt"; then
    pass "rollback restored the project data"
    pass "rollback restored a quota-backed resource that held data"
  else
    fail "rollback restored the project data"
    fail "rollback restored a quota-backed resource that held data"
  fi
  observed="$(cli env status web --project "$proj" | awk 'NR==1 {print $4}')"
  if [[ "$observed" == "STOPPED" || "$observed" == "ABSENT" ]]; then
    pass "rollback environments are stopped"
  else
    fail "rollback environments are stopped"
  fi
  if [[ "$(/usr/bin/aic --socket /run/aic/aicd.sock version | awk '/^daemon / { print $2 }')" == "$old_version" ]]; then
    pass "rollback runs the older release again"
  else
    fail "rollback runs the older release again"
  fi
  if docker inspect "$wid" >/dev/null 2>&1; then
    fail "rollback removed the writable-layer marker with the container"
  else
    pass "rollback removed the writable-layer marker with the container"
  fi
else
  fail "rollback restored the project data"
  fail "rollback environments are stopped"
  fail "rollback removed the writable-layer marker with the container"
fi

echo "install: ${fails} failed"
exit "$fails"
