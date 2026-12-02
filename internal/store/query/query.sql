-- name: InsertWorkspace :exec
INSERT INTO workspaces (id, name, created_at) VALUES (?, ?, ?);

-- name: GetWorkspace :one
SELECT id, name, created_at FROM workspaces WHERE id = ?;

-- name: ListWorkspaces :many
SELECT id, name, created_at FROM workspaces ORDER BY created_at, id;

-- name: InsertProject :exec
INSERT INTO projects (id, workspace_id, name, created_at) VALUES (?, ?, ?, ?);

-- name: GetProject :one
SELECT id, workspace_id, name, created_at FROM projects WHERE id = ?;

-- name: ListProjectsByWorkspace :many
SELECT id, workspace_id, name, created_at FROM projects
WHERE workspace_id = ? ORDER BY created_at, id;

-- name: InsertEnvironment :exec
INSERT INTO environments (
  id, project_id, workspace_id, name, desired_state, desired_revision, observed_state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetEnvironment :one
SELECT id, project_id, workspace_id, name, desired_state, desired_revision, observed_state, created_at,
  desired_image, desired_cpu_millis, desired_memory_bytes, desired_pids
FROM environments WHERE id = ?;

-- name: ListEnvironmentsByProject :many
SELECT id, project_id, workspace_id, name, desired_state, desired_revision, observed_state, created_at,
  desired_image, desired_cpu_millis, desired_memory_bytes, desired_pids
FROM environments WHERE project_id = ? ORDER BY created_at, id;

-- name: ListEnvironments :many
SELECT id, project_id, workspace_id, name, desired_state, desired_revision, observed_state, created_at,
  desired_image, desired_cpu_millis, desired_memory_bytes, desired_pids
FROM environments ORDER BY created_at, id;

-- name: GetEnvironmentByName :one
SELECT id, project_id, workspace_id, name, desired_state, desired_revision, observed_state, created_at,
  desired_image, desired_cpu_millis, desired_memory_bytes, desired_pids
FROM environments
WHERE project_id = ? AND name = ?
  AND NOT (desired_state = 'DELETED' AND observed_state = 'ABSENT');

-- name: UpdateEnvironmentConfig :execrows
UPDATE environments
SET desired_image = ?, desired_cpu_millis = ?, desired_memory_bytes = ?, desired_pids = ?,
  desired_revision = desired_revision + 1
WHERE id = ? AND desired_revision = ? AND desired_state != 'DELETED';

-- name: UpdateEnvironmentDesired :execrows
UPDATE environments
SET desired_state = ?, desired_revision = desired_revision + 1
WHERE id = ? AND desired_revision = ? AND desired_state != 'DELETED';

-- name: UpdateEnvironmentObserved :execrows
UPDATE environments
SET observed_state = ?
WHERE id = ?;

-- name: InsertRuntimeInstance :exec
INSERT INTO runtime_instances (id, environment_id, project_id, generation, created_at)
VALUES (?, ?, ?, ?, ?);

-- name: GetRuntimeInstance :one
SELECT id, environment_id, project_id, generation, created_at, container_id, launcher_instance_id,
  sidecar_container_id, sidecar_cert_serial, sidecar_cert_not_after
FROM runtime_instances WHERE id = ?;

-- name: GetLatestRuntime :one
SELECT id, environment_id, project_id, generation, created_at, container_id, launcher_instance_id,
  sidecar_container_id, sidecar_cert_serial, sidecar_cert_not_after
FROM runtime_instances
WHERE environment_id = ?
ORDER BY generation DESC
LIMIT 1;

-- name: SetRuntimeObservation :exec
UPDATE runtime_instances
SET container_id = ?, launcher_instance_id = ?
WHERE id = ?;

-- name: MaxRuntimeGeneration :one
SELECT COALESCE(MAX(generation), 0) FROM runtime_instances WHERE environment_id = ?;

-- name: InsertRuntimeConfig :exec
INSERT INTO runtime_configs (
  runtime_instance_id, image_ref, resolved_image_id, cpu_millis, memory_bytes, pids
) VALUES (?, ?, ?, ?, ?, ?);

-- name: GetRuntimeConfig :one
SELECT runtime_instance_id, image_ref, resolved_image_id, cpu_millis, memory_bytes, pids
FROM runtime_configs WHERE runtime_instance_id = ?;

-- name: InsertJob :exec
INSERT INTO jobs (
  id, environment_id, project_id, status, termination_reason, exit_code, revision, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetJob :one
SELECT id, environment_id, project_id, status, termination_reason, exit_code, revision, created_at, started_at, finished_at,
  launch_spec, log_max_bytes
FROM jobs WHERE id = ?;

-- name: GetActiveJob :one
SELECT id, environment_id, project_id, status, termination_reason, exit_code, revision, created_at, started_at, finished_at,
  launch_spec, log_max_bytes
FROM jobs
WHERE environment_id = ? AND status IN ('PENDING', 'STARTING', 'RUNNING', 'CANCELING');

-- name: SetJobLaunch :exec
UPDATE jobs SET launch_spec = ?, log_max_bytes = ? WHERE id = ?;

-- name: UpdateJobStatus :execrows
UPDATE jobs
SET status = ?,
    termination_reason = COALESCE(?, termination_reason),
    exit_code = COALESCE(?, exit_code),
    revision = revision + 1,
    started_at = COALESCE(?, started_at),
    finished_at = COALESCE(?, finished_at)
WHERE id = ? AND revision = ?;

-- name: InsertAttempt :exec
INSERT INTO attempts (id, job_id, environment_id, project_id, runtime_generation, process_observed, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetAttempt :one
SELECT id, job_id, environment_id, project_id, runtime_generation, process_observed, created_at
FROM attempts WHERE id = ?;

-- name: GetAttemptByJob :one
SELECT id, job_id, environment_id, project_id, runtime_generation, process_observed, created_at
FROM attempts WHERE job_id = ? ORDER BY created_at DESC LIMIT 1;

-- name: MarkAttemptProcessObserved :exec
UPDATE attempts SET process_observed = 1 WHERE id = ?;

-- name: InsertSession :exec
INSERT INTO sessions (runtime_instance_id, epoch, updated_at) VALUES (?, ?, ?);

-- name: GetSession :one
SELECT runtime_instance_id, epoch, updated_at FROM sessions WHERE runtime_instance_id = ?;

-- name: UpdateSessionEpoch :execrows
UPDATE sessions SET epoch = ?, updated_at = ? WHERE runtime_instance_id = ?;

-- name: SetSidecarCertificate :exec
UPDATE runtime_instances
SET sidecar_cert_serial = ?, sidecar_cert_not_after = ?
WHERE id = ?;

-- name: SetSidecarContainer :exec
UPDATE runtime_instances SET sidecar_container_id = ? WHERE id = ?;

-- name: InsertSupervisorSession :exec
INSERT INTO supervisor_sessions (
  runtime_instance_id, session_id, epoch, supervisor_instance_id, connected, updated_at
) VALUES (?, ?, ?, ?, ?, ?);

-- name: GetSupervisorSession :one
SELECT runtime_instance_id, session_id, epoch, supervisor_instance_id, connected, updated_at
FROM supervisor_sessions WHERE runtime_instance_id = ?;

-- name: ReplaceSupervisorSession :execrows
UPDATE supervisor_sessions
SET session_id = ?, epoch = ?, supervisor_instance_id = ?, connected = 1, updated_at = ?
WHERE runtime_instance_id = ? AND epoch < ?;

-- name: DisconnectSupervisorSession :execrows
UPDATE supervisor_sessions
SET connected = 0, updated_at = ?
WHERE runtime_instance_id = ? AND epoch = ? AND connected = 1;

-- name: DisconnectAllSupervisorSessions :exec
UPDATE supervisor_sessions SET connected = 0, updated_at = ? WHERE connected = 1;

-- name: GetOperationByKey :one
SELECT id, scope_type, scope_id, idempotency_key, fingerprint, payload, state, operation_type, target_id, revision, created_at
FROM operations
WHERE scope_type = ? AND scope_id = ? AND idempotency_key = ?;

-- name: InsertOperation :exec
INSERT INTO operations (
  id, scope_type, scope_id, idempotency_key, fingerprint, payload, state, operation_type, target_id, revision, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateOperationState :execrows
UPDATE operations
SET state = ?, revision = revision + 1
WHERE id = ? AND revision = ?;

-- name: ListOperationsByState :many
SELECT id, scope_type, scope_id, idempotency_key, fingerprint, payload, state, operation_type, target_id, revision, created_at
FROM operations WHERE state = ? ORDER BY created_at, id;

-- name: InsertOperationAttempt :exec
INSERT INTO operation_attempts (id, operation_id, attempt_number, started_at)
VALUES (?, ?, ?, ?);

-- name: FinishOperationAttempt :exec
UPDATE operation_attempts
SET finished_at = ?, outcome = ?
WHERE operation_id = ? AND attempt_number = ?;

-- name: NextOperationAttemptNumber :one
SELECT COALESCE(MAX(attempt_number), 0) + 1 FROM operation_attempts WHERE operation_id = ?;

-- name: GetOpenOperationAttempt :one
SELECT id, operation_id, attempt_number, started_at, finished_at, outcome
FROM operation_attempts
WHERE operation_id = ? AND finished_at IS NULL
ORDER BY attempt_number DESC
LIMIT 1;

-- name: GetOperationAttemptByNumber :one
SELECT id, operation_id, attempt_number, started_at, finished_at, outcome
FROM operation_attempts
WHERE operation_id = ? AND attempt_number = ?;

-- name: InsertRecoveryFinding :exec
INSERT INTO recovery_findings (id, job_id, attempt_id, source, finding, exhausted, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: ListRecoveryFindingsByAttempt :many
SELECT id, job_id, attempt_id, source, finding, exhausted, created_at
FROM recovery_findings WHERE attempt_id = ? ORDER BY created_at, id;

-- name: InsertTermination :exec
INSERT INTO terminations (
  operation_id, job_id, reason, job_cancel_grace_ms, runtime_stop_grace_ms, termination_verify_ms,
  job_cancel_deadline, runtime_stop_deadline, verify_deadline, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetTermination :one
SELECT operation_id, job_id, reason, job_cancel_grace_ms, runtime_stop_grace_ms, termination_verify_ms,
  job_cancel_deadline, runtime_stop_deadline, verify_deadline, created_at
FROM terminations WHERE operation_id = ?;

-- name: GetTerminationByJob :one
SELECT operation_id, job_id, reason, job_cancel_grace_ms, runtime_stop_grace_ms, termination_verify_ms,
  job_cancel_deadline, runtime_stop_deadline, verify_deadline, created_at
FROM terminations WHERE job_id = ?;
