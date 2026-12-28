#!/usr/bin/env bash
# Prints one result per gates.tsv row from the logs of a run, then one per gate.
# A gap, a missing log, a missing line, and a suite log that contains FAIL are
# all NOT_RUN, and NOT_RUN fails. A required line that contains * is a whole-line
# glob: * matches the variable part of that one PASS line.
set -euo pipefail

logs="$1"
list="$(dirname "$0")/gates.tsv"
declare -A bad
declare -A log_text
declare -A log_failed
order=()
missing=0

suite_log() {
  local suite="$1"
  local file="$logs/$suite.log"
  if [[ -v "log_text[$suite]" ]]; then
    return 0
  fi
  if [[ ! -f "$file" ]]; then
    log_text[$suite]=""
    log_failed[$suite]=1
    return 0
  fi
  log_text[$suite]="$(tr -d '\r' <"$file")"
  if grep -q '^FAIL' <<<"${log_text[$suite]}"; then
    log_failed[$suite]=1
  else
    log_failed[$suite]=0
  fi
}

line_found() {
  local suite="$1" want="$2" got
  suite_log "$suite"
  [[ "${log_failed[$suite]}" -eq 0 ]] || return 1
  if [[ "$want" == *'*'* ]]; then
    while IFS= read -r got || [[ -n "$got" ]]; do
      [[ "$got" == $want ]] && return 0
    done <<<"${log_text[$suite]}"
    return 1
  fi
  grep -Fxq -- "$want" <<<"${log_text[$suite]}"
}

while IFS=$'\t' read -r gate clause suite line; do
  [[ -z "$gate" || "$gate" == \#* ]] && continue
  [[ -v "bad[$gate]" ]] || { bad[$gate]=0; order+=("$gate"); }
  if [[ "$suite" != "-" ]] && line_found "$suite" "$line"; then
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
