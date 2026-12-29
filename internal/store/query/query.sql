-- name: InsertWorkspace :exec
INSERT INTO workspaces (id, name, created_at) VALUES (?, ?, ?);

-- name: GetWorkspace :one
SELECT id, name, created_at FROM workspaces WHERE id = ?;

-- name: ListWorkspaces :many
SELECT id, name, created_at FROM workspaces ORDER BY created_at, id;

-- name: InsertProject :exec
INSERT INTO projects (id, workspace_id, name, created_at) VALUES (?, ?, ?, ?);

-- name: GetProject :one
SELECT id, workspace_id, name, created_at, project_uid, project_gid FROM projects WHERE id = ?;

-- name: ListProjectsByWorkspace :many
SELECT id, workspace_id, name, created_at, project_uid, project_gid FROM projects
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

-- name: GetRuntimeByEnvironmentGeneration :one
SELECT id, environment_id, project_id, generation, created_at, container_id, launcher_instance_id,
  sidecar_container_id, sidecar_cert_serial, sidecar_cert_not_after
FROM runtime_instances
WHERE environment_id = ? AND generation = ?;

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

-- name: GetOperation :one
SELECT id, scope_type, scope_id, idempotency_key, fingerprint, payload, state, operation_type, target_id, revision, created_at
FROM operations WHERE id = ?;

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

-- name: MaxProjectUID :one
SELECT COALESCE(MAX(project_uid), 0) FROM projects;

-- name: SetProjectIdentity :execrows
UPDATE projects SET project_uid = ?, project_gid = ? WHERE id = ? AND project_uid IS NULL;

-- name: GetProjectIdentity :one
SELECT project_uid, project_gid FROM projects WHERE id = ?;

-- name: InsertStorageResource :exec
INSERT INTO storage_resources (
  id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetStorageResource :one
SELECT id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid,
  identity_dev, identity_ino, payload_dev, payload_ino, deletion_operation_id, purged_at, created_at, xfs_projid
FROM storage_resources WHERE id = ?;

-- name: ListStorageResourcesByProject :many
SELECT id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid,
  identity_dev, identity_ino, payload_dev, payload_ino, deletion_operation_id, purged_at, created_at, xfs_projid
FROM storage_resources WHERE project_id = ? ORDER BY created_at, id;

-- name: MarkStorageResourceReady :execrows
UPDATE storage_resources
SET state = 'READY', generation = generation + 1,
  identity_dev = ?, identity_ino = ?, payload_dev = ?, payload_ino = ?
WHERE id = ? AND state = 'PROVISIONING' AND generation = ?;

-- name: UpdateStorageResourceState :execrows
UPDATE storage_resources
SET state = ?, generation = generation + 1
WHERE id = ? AND state = ? AND generation = ?;

-- name: MarkStorageResourceDeleting :execrows
UPDATE storage_resources
SET state = 'DELETE_REQUESTED', generation = generation + 1, deletion_operation_id = ?
WHERE id = ? AND state = 'READY' AND generation = ?;

-- name: MarkStorageResourcePurged :execrows
UPDATE storage_resources
SET state = 'PURGED', generation = generation + 1, purged_at = ?
WHERE id = ? AND state = 'QUARANTINED' AND generation = ?;

-- name: SetStorageResourceOwner :execrows
UPDATE storage_resources
SET owner_uid = ?, owner_gid = ?, generation = generation + 1
WHERE id = ? AND state = 'READY' AND generation = ?;

-- name: InsertStorageBinding :exec
INSERT INTO storage_bindings (
  id, project_id, environment_id, resource_id, mount_target, access_mode, state, generation, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetStorageBinding :one
SELECT id, project_id, environment_id, resource_id, mount_target, access_mode, state, generation, created_at
FROM storage_bindings WHERE id = ?;

-- name: ListStorageBindingsByEnvironment :many
SELECT id, project_id, environment_id, resource_id, mount_target, access_mode, state, generation, created_at
FROM storage_bindings WHERE environment_id = ? AND project_id = ? ORDER BY created_at, id;

-- name: ListStorageBindingsByResource :many
SELECT id, project_id, environment_id, resource_id, mount_target, access_mode, state, generation, created_at
FROM storage_bindings WHERE resource_id = ? ORDER BY created_at, id;

-- name: ListActiveBindingsByEnvironment :many
SELECT id, project_id, environment_id, resource_id, mount_target, access_mode, state, generation, created_at
FROM storage_bindings
WHERE environment_id = ? AND state = 'ACTIVE'
ORDER BY mount_target, id;

-- name: UpdateStorageBindingState :execrows
UPDATE storage_bindings
SET state = ?, generation = generation + 1
WHERE id = ? AND state = ? AND generation = ?;

-- name: CountLiveBindings :one
SELECT COUNT(*) FROM storage_bindings
WHERE resource_id = ? AND state IN ('ACTIVE', 'REVOKING');

-- name: CountLiveWriters :one
SELECT COUNT(*) FROM mount_instances mi
JOIN mount_plan_entries e
  ON e.runtime_instance_id = mi.runtime_instance_id AND e.binding_id = mi.binding_id
WHERE e.resource_id = ? AND mi.access IN ('VERIFIED_RW', 'UNKNOWN')
  AND mi.runtime_instance_id != ?;

-- name: CountLiveAccess :one
SELECT COUNT(*) FROM mount_instances mi
JOIN mount_plan_entries e
  ON e.runtime_instance_id = mi.runtime_instance_id AND e.binding_id = mi.binding_id
WHERE e.resource_id = ? AND mi.access IN ('VERIFIED_RO', 'VERIFIED_RW', 'UNKNOWN');

-- name: InsertMountPlan :exec
INSERT INTO mount_plans (runtime_instance_id, generation, plan_hash, created_at)
VALUES (?, ?, ?, ?);

-- name: GetMountPlan :one
SELECT runtime_instance_id, generation, plan_hash, created_at
FROM mount_plans WHERE runtime_instance_id = ?;

-- name: InsertMountPlanEntry :exec
INSERT INTO mount_plan_entries (
  runtime_instance_id, binding_id, resource_id, source, destination, read_only, payload_dev, payload_ino
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListMountPlanEntries :many
SELECT runtime_instance_id, binding_id, resource_id, source, destination, read_only, payload_dev, payload_ino
FROM mount_plan_entries WHERE runtime_instance_id = ? ORDER BY destination, binding_id;

-- name: UpsertMountInstance :exec
INSERT INTO mount_instances (runtime_instance_id, binding_id, generation, access, observed_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(runtime_instance_id, binding_id) DO UPDATE
SET access = excluded.access, observed_at = excluded.observed_at, generation = excluded.generation
WHERE mount_instances.access != 'DETACHED_VERIFIED';

-- name: ListMountInstancesByRuntime :many
SELECT runtime_instance_id, binding_id, generation, access, observed_at
FROM mount_instances WHERE runtime_instance_id = ? ORDER BY binding_id;

-- name: ListMountObservationsByEnvironment :many
SELECT mi.binding_id, b.resource_id, b.mount_target, mi.access, mi.generation
FROM mount_instances mi
JOIN storage_bindings b ON b.id = mi.binding_id
JOIN runtime_instances r ON r.id = mi.runtime_instance_id
WHERE r.environment_id = ? AND r.id = ?
ORDER BY b.mount_target, mi.binding_id;

-- name: DetachMountInstances :exec
UPDATE mount_instances
SET access = 'DETACHED_VERIFIED', observed_at = ?
WHERE runtime_instance_id = ? AND access != 'DETACHED_VERIFIED';

-- name: ListRevokingBindings :many
SELECT id, project_id, environment_id, resource_id, mount_target, access_mode, state, generation, created_at
FROM storage_bindings WHERE state = 'REVOKING' ORDER BY created_at, id;

-- name: CountUndetachedByBinding :one
SELECT COUNT(*) FROM mount_instances
WHERE binding_id = ? AND access != 'DETACHED_VERIFIED';
