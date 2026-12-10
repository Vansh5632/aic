-- name: GetHostPolicy :one
SELECT id, generation, workload_cpu_millis, workload_memory_bytes, workload_pids, workload_swap_bytes,
  control_cpu_millis, control_memory_bytes, control_pids, control_swap_bytes, headroom_memory_bytes,
  control_memory_low_bytes, cpu_weight, overcommit_numerator, overcommit_denominator,
  storage_byte_pool, storage_inode_pool,
  psi_cpu_high, psi_cpu_low, psi_memory_high, psi_memory_low, psi_io_high, psi_io_low,
  psi_sample_ms, psi_sustain_ms, psi_recovery_ms, overallocated, created_at
FROM host_policy WHERE id = 1;

-- name: InsertHostPolicy :exec
INSERT INTO host_policy (
  id, generation, workload_cpu_millis, workload_memory_bytes, workload_pids, workload_swap_bytes,
  control_cpu_millis, control_memory_bytes, control_pids, control_swap_bytes, headroom_memory_bytes,
  control_memory_low_bytes, cpu_weight, overcommit_numerator, overcommit_denominator,
  storage_byte_pool, storage_inode_pool,
  psi_cpu_high, psi_cpu_low, psi_memory_high, psi_memory_low, psi_io_high, psi_io_low,
  psi_sample_ms, psi_sustain_ms, psi_recovery_ms, overallocated, created_at
) VALUES (
  1, ?, ?, ?, ?, ?,
  ?, ?, ?, ?, ?,
  ?, ?, ?, ?,
  ?, ?,
  ?, ?, ?, ?, ?, ?,
  ?, ?, ?, ?, ?
);

-- name: UpdateHostPolicy :execrows
UPDATE host_policy SET
  generation = ?, workload_cpu_millis = ?, workload_memory_bytes = ?, workload_pids = ?, workload_swap_bytes = ?,
  control_cpu_millis = ?, control_memory_bytes = ?, control_pids = ?, control_swap_bytes = ?, headroom_memory_bytes = ?,
  control_memory_low_bytes = ?, cpu_weight = ?, overcommit_numerator = ?, overcommit_denominator = ?,
  storage_byte_pool = ?, storage_inode_pool = ?,
  psi_cpu_high = ?, psi_cpu_low = ?, psi_memory_high = ?, psi_memory_low = ?, psi_io_high = ?, psi_io_low = ?,
  psi_sample_ms = ?, psi_sustain_ms = ?, psi_recovery_ms = ?, overallocated = ?, created_at = ?
WHERE id = 1 AND generation = ?;

-- name: GetProjectBudget :one
SELECT project_id, weight, budget_generation, cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes
FROM project_budgets WHERE project_id = ?;

-- name: InsertProjectBudget :exec
INSERT INTO project_budgets (
  project_id, weight, budget_generation, cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateProjectBudget :execrows
UPDATE project_budgets SET
  weight = ?, budget_generation = ?, cpu_millis = ?, memory_bytes = ?, pids = ?, swap_bytes = ?,
  storage_bytes = ?, storage_inodes = ?
WHERE project_id = ? AND budget_generation = ?;

-- name: InsertRuntimeAllocation :exec
INSERT INTO runtime_allocations (
  id, environment_id, project_id, runtime_generation, operation_id, policy_generation, budget_generation,
  cpu_millis, memory_bytes, pids, swap_bytes, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetRuntimeAllocation :one
SELECT id, environment_id, project_id, runtime_generation, operation_id, policy_generation, budget_generation,
  cpu_millis, memory_bytes, pids, swap_bytes, state, created_at
FROM runtime_allocations
WHERE environment_id = ? AND runtime_generation = ?;

-- name: GetRuntimeAllocationByOperation :one
SELECT id, environment_id, project_id, runtime_generation, operation_id, policy_generation, budget_generation,
  cpu_millis, memory_bytes, pids, swap_bytes, state, created_at
FROM runtime_allocations WHERE operation_id = ?;

-- name: ListChargedRuntimeAllocations :many
SELECT id, environment_id, project_id, runtime_generation, operation_id, policy_generation, budget_generation,
  cpu_millis, memory_bytes, pids, swap_bytes, state, created_at
FROM runtime_allocations
WHERE state != 'RELEASED'
ORDER BY environment_id, runtime_generation;

-- name: UpdateRuntimeAllocationState :execrows
UPDATE runtime_allocations SET state = ?
WHERE id = ? AND state = ?;

-- name: SumChargedRuntime :one
SELECT
  CAST(COALESCE(SUM(cpu_millis), 0) AS INTEGER) AS cpu_millis,
  CAST(COALESCE(SUM(memory_bytes), 0) AS INTEGER) AS memory_bytes,
  CAST(COALESCE(SUM(pids), 0) AS INTEGER) AS pids,
  CAST(COALESCE(SUM(swap_bytes), 0) AS INTEGER) AS swap_bytes
FROM runtime_allocations
WHERE state != 'RELEASED';

-- name: SumChargedRuntimeByProject :one
SELECT
  CAST(COALESCE(SUM(cpu_millis), 0) AS INTEGER) AS cpu_millis,
  CAST(COALESCE(SUM(memory_bytes), 0) AS INTEGER) AS memory_bytes,
  CAST(COALESCE(SUM(pids), 0) AS INTEGER) AS pids,
  CAST(COALESCE(SUM(swap_bytes), 0) AS INTEGER) AS swap_bytes
FROM runtime_allocations
WHERE state != 'RELEASED' AND project_id = ?;

-- name: CountBlockedRuntimeAllocations :one
SELECT COUNT(*) FROM runtime_allocations WHERE state IN ('BLOCKED', 'RECONCILING');

-- name: InsertEnforcementVerdict :exec
INSERT INTO enforcement_verdicts (
  id, allocation_id, runtime_generation, policy_generation, budget_generation, passed, detail, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: LatestEnforcementVerdict :one
SELECT id, allocation_id, runtime_generation, policy_generation, budget_generation, passed, detail, created_at
FROM enforcement_verdicts
WHERE allocation_id = ?
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: NextAdmissionSeq :one
UPDATE admission_seq SET next_seq = next_seq + 1 WHERE id = 1 RETURNING next_seq - 1;

-- name: InsertAdmissionRequest :exec
INSERT INTO admission_requests (
  id, project_id, environment_id, resource_id, queue, class, enqueue_seq, idempotency_key, fingerprint,
  cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes, operation_id, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListWaitingAdmissionRequests :many
SELECT id, project_id, environment_id, resource_id, queue, class, enqueue_seq, idempotency_key, fingerprint,
  cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes, operation_id, created_at
FROM admission_requests
WHERE class IN ('QUEUED', 'WAITING_CAPACITY', 'WAITING_PRESSURE', 'WAITING_DEPENDENCY', 'UNSCHEDULABLE')
ORDER BY enqueue_seq;

-- name: UpdateAdmissionClass :execrows
UPDATE admission_requests SET class = ? WHERE id = ? AND class = ?;

-- name: ListRuntimeAdmissionByEnvironment :many
SELECT id, project_id, environment_id, resource_id, queue, class, enqueue_seq, idempotency_key, fingerprint,
  cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes, operation_id, created_at
FROM admission_requests
WHERE environment_id = ? AND queue = 'runtime'
ORDER BY enqueue_seq;

-- name: ListAdmissionByResource :many
SELECT id, project_id, environment_id, resource_id, queue, class, enqueue_seq, idempotency_key, fingerprint,
  cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes, operation_id, created_at
FROM admission_requests
WHERE resource_id = ?
ORDER BY enqueue_seq;

-- name: ListProjectBudgets :many
SELECT project_id, weight, budget_generation, cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes
FROM project_budgets
ORDER BY project_id;

-- name: GetAdmissionRequestByKey :one
SELECT id, project_id, environment_id, resource_id, queue, class, enqueue_seq, idempotency_key, fingerprint,
  cpu_millis, memory_bytes, pids, swap_bytes, storage_bytes, storage_inodes, operation_id, created_at
FROM admission_requests
WHERE project_id = ? AND queue = ? AND idempotency_key = ?;

-- name: NextXFSProjid :one
UPDATE xfs_projid_counter SET next_id = next_id + 1 WHERE id = 1 RETURNING next_id - 1;

-- name: SetStorageProjid :execrows
UPDATE storage_resources SET xfs_projid = ? WHERE id = ? AND xfs_projid IS NULL;

-- name: InsertStorageReservation :exec
INSERT INTO storage_quota_reservations (
  id, resource_id, project_id, xfs_projid, byte_quota, inode_quota, state, operation_id, policy_generation, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetOpenStorageReservation :one
SELECT id, resource_id, project_id, xfs_projid, byte_quota, inode_quota, state, operation_id, policy_generation, created_at
FROM storage_quota_reservations
WHERE resource_id = ? AND state != 'RELEASED';

-- name: ListChargedStorageReservations :many
SELECT id, resource_id, project_id, xfs_projid, byte_quota, inode_quota, state, operation_id, policy_generation, created_at
FROM storage_quota_reservations
WHERE state != 'RELEASED'
ORDER BY xfs_projid;

-- name: UpdateStorageReservationState :execrows
UPDATE storage_quota_reservations SET state = ? WHERE id = ? AND state = ?;
