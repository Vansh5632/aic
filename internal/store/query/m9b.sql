-- name: GetEnvironmentStart :one
SELECT environment_id, boot_id, desired_revision, generation, prior_started_at, ended_reason, created_at
FROM environment_starts WHERE environment_id = ?;

-- name: PutEnvironmentStart :exec
INSERT INTO environment_starts (
  environment_id, boot_id, desired_revision, generation, prior_started_at, ended_reason, created_at
) VALUES (?, ?, ?, ?, ?, '', ?)
ON CONFLICT (environment_id) DO UPDATE SET
  boot_id = excluded.boot_id, desired_revision = excluded.desired_revision,
  generation = excluded.generation, prior_started_at = excluded.prior_started_at,
  ended_reason = '', created_at = excluded.created_at;

-- name: SetEnvironmentEndedReason :exec
UPDATE environment_starts SET ended_reason = ? WHERE environment_id = ?;

-- A configuration write advances the desired revision and is not a start request.
-- name: CarryEnvironmentStart :exec
UPDATE environment_starts SET desired_revision = desired_revision + 1
WHERE environment_id = ? AND desired_revision = ?;

-- name: ListOpenQuarantines :many
SELECT id, scope, resource_id, generation, reason, state, detected_at, verified_at, resolved_at
FROM quarantine_records WHERE state != 'RELEASED' ORDER BY detected_at, id;
