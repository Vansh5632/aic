#!/usr/bin/env bash
# M5b checks. The lab provisioner sets userns-remap to default.
# This script reports the result it actually observed. It does not invent a pass.
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
lab="${M5B_LAB:-/home/vansh5632/aic/lab}"
chmod +x test/qualification/m5b/gates.sh

if [[ -d "$lab" ]] && (cd "$lab" && vagrant status 2>/dev/null | grep -q 'running'); then
  echo "m5b: lab VM is running"
  (cd "$lab" && vagrant ssh -c 'bash -s' < test/qualification/m5b/gates.sh)
else
  echo "m5b: lab VM is not running; FR-52, the M3 rerun, and the M4 rerun were not run"
  exit 1
fi
