-- name: GetMaintenanceBarrier :one
SELECT id, closed, export_id, updated_at FROM maintenance_barrier WHERE id = 1;

-- name: CloseMaintenanceBarrier :execrows
UPDATE maintenance_barrier
SET closed = 1, export_id = ?, updated_at = ?
WHERE id = 1 AND closed = 0;

-- name: OpenMaintenanceBarrier :execrows
UPDATE maintenance_barrier
SET closed = 0, export_id = NULL, updated_at = ?
WHERE id = 1 AND closed = 1;

-- name: GetRestoreState :one
SELECT id, pending, export_id, updated_at FROM restore_state WHERE id = 1;

-- name: SetRestorePending :execrows
UPDATE restore_state
SET pending = 1, export_id = ?, updated_at = ?
WHERE id = 1;

-- name: ClearRestorePending :execrows
UPDATE restore_state
SET pending = 0, export_id = NULL, updated_at = ?
WHERE id = 1 AND pending = 1;

-- name: InsertBackupExport :exec
INSERT INTO backup_exports (
  id, name, state, operation_id, accept_missing, created_at, updated_at,
  finished_at, file_count, byte_count, failure
) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, 0, 0, '');

-- name: GetBackupExport :one
SELECT id, name, state, operation_id, accept_missing, created_at, updated_at,
  finished_at, file_count, byte_count, failure
FROM backup_exports WHERE id = ?;

-- name: GetBackupExportByName :one
SELECT id, name, state, operation_id, accept_missing, created_at, updated_at,
  finished_at, file_count, byte_count, failure
FROM backup_exports WHERE name = ?;

-- name: ListBackupExports :many
SELECT id, name, state, operation_id, accept_missing, created_at, updated_at,
  finished_at, file_count, byte_count, failure
FROM backup_exports ORDER BY created_at, id;

-- name: ListOpenBackupExports :many
SELECT id, name, state, operation_id, accept_missing, created_at, updated_at,
  finished_at, file_count, byte_count, failure
FROM backup_exports WHERE state IN ('CAPTURING', 'VERIFYING') ORDER BY created_at, id;

-- name: UpdateBackupExportState :execrows
UPDATE backup_exports
SET state = ?, updated_at = ?
WHERE id = ? AND state = ?;

-- name: FinishBackupExport :execrows
UPDATE backup_exports
SET state = ?, updated_at = ?, finished_at = ?, file_count = ?, byte_count = ?, failure = ?
WHERE id = ? AND state = ?;

-- name: ListJobs :many
SELECT id, environment_id, project_id, status, termination_reason, exit_code, revision, created_at, started_at, finished_at,
  launch_spec, log_max_bytes
FROM jobs ORDER BY created_at, id;

-- name: ListStorageResources :many
SELECT id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid,
  identity_dev, identity_ino, payload_dev, payload_ino, deletion_operation_id, purged_at, created_at, xfs_projid
FROM storage_resources ORDER BY created_at, id;

-- name: ListNetworkResources :many
SELECT id, project_id, name, profile, state, generation, quarantined, created_at
FROM network_resources ORDER BY created_at, id;

-- name: ListOperations :many
SELECT id, scope_type, scope_id, idempotency_key, fingerprint, payload, state, operation_type, target_id, revision, created_at
FROM operations ORDER BY created_at, id;

-- name: StopDesiredRunning :exec
UPDATE environments
SET desired_state = 'STOPPED', desired_revision = desired_revision + 1
WHERE desired_state = 'RUNNING';

-- name: RewriteRestoredResource :execrows
UPDATE storage_resources
SET identity_dev = ?, identity_ino = ?, payload_dev = ?, payload_ino = ?,
    owner_uid = ?, owner_gid = ?
WHERE id = ?;

-- name: ListProjects :many
SELECT id, workspace_id, name, created_at, project_uid, project_gid FROM projects ORDER BY id;

-- name: ListRuntimeInstances :many
SELECT id, environment_id, project_id, generation, created_at, container_id, launcher_instance_id,
  sidecar_container_id, sidecar_cert_serial, sidecar_cert_not_after
FROM runtime_instances ORDER BY environment_id, generation;

-- name: ListNetworkAttachments :many
SELECT id, project_id, environment_id, network_id, runtime_id, generation, state, created_at,
  authorization, ipv4, mac, veth_name, veth_index, policy_generation, verified_at, role
FROM network_attachments ORDER BY created_at, id;

-- name: RecoverNetworkResource :execrows
UPDATE network_resources
SET state = 'RECOVERY_REQUIRED', generation = generation + 1
WHERE id = ? AND state = ?;
