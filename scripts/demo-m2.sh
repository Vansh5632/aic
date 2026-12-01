#!/usr/bin/env bash
# Create a workspace, a project, and an environment, restart aicd, and print the rows.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
tmp="$(mktemp -d)"
trap 'kill "$pid" 2>/dev/null || true; rm -rf "$tmp"' EXIT

socket="$tmp/aic.sock"
db="$tmp/aic.db"
CGO_ENABLED=1 go build -o "$tmp/aicd" ./cmd/aicd
CGO_ENABLED=0 go build -o "$tmp/aic" ./cmd/aic

"$tmp/aicd" --socket "$socket" --db "$db" --migrations "$root/migrations" &
pid="$!"
for _ in 1 2 3 4 5 6 7 8 9 10; do
  [[ -S "$socket" ]] && break
  sleep 0.1
done

workspace="$("$tmp/aic" --socket "$socket" workspace create lab --idempotency-key demo-ws | awk '{print $1}')"
project="$("$tmp/aic" --socket "$socket" project create demo --workspace "$workspace" --idempotency-key demo-proj | awk '{print $1}')"
"$tmp/aic" --socket "$socket" env create box --project "$project" --idempotency-key demo-env

kill "$pid"
wait "$pid" || true
"$tmp/aicd" --socket "$socket" --db "$db" --migrations "$root/migrations" &
pid="$!"
for _ in 1 2 3 4 5 6 7 8 9 10; do
  [[ -S "$socket" ]] && break
  sleep 0.1
done

echo "after restart:"
"$tmp/aic" --socket "$socket" workspace list
"$tmp/aic" --socket "$socket" project list --workspace "$workspace"
"$tmp/aic" --socket "$socket" env list --project "$project"
sqlite3 "$db" "SELECT 'workspace', id, name FROM workspaces UNION ALL SELECT 'project', id, name FROM projects UNION ALL SELECT 'environment', id, name FROM environments;"
