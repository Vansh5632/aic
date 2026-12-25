#!/usr/bin/env bash
# Prints one result per gates.tsv row from the logs of a run, then one per gate.
# A gap, a missing log, and a missing line are all NOT_RUN, and NOT_RUN fails.
set -euo pipefail

logs="$1"
list="$(dirname "$0")/gates.tsv"
declare -A bad
order=()
missing=0
while IFS=$'\t' read -r gate clause suite line; do
  [[ -z "$gate" || "$gate" == \#* ]] && continue
  [[ -v "bad[$gate]" ]] || { bad[$gate]=0; order+=("$gate"); }
  if [[ "$suite" != "-" && -f "$logs/$suite.log" ]] && grep -Fxq -- "$line" <(tr -d '\r' <"$logs/$suite.log"); then
    continue
  fi
  bad[$gate]=$((bad[$gate] + 1))
  missing=$((missing + 1))
  echo "NOT_RUN $gate [$clause] $suite: $line"
done <"$list"
for gate in "${order[@]}"; do
  if [[ "${bad[$gate]}" -eq 0 ]]; then echo "GATE $gate PASS"; else echo "GATE $gate NOT_RUN ${bad[$gate]}"; fi
done
[[ "$missing" -eq 0 ]]
