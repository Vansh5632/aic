CREATE TABLE host_policy (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  workload_cpu_millis INTEGER NOT NULL CHECK (workload_cpu_millis > 0),
  workload_memory_bytes INTEGER NOT NULL CHECK (workload_memory_bytes > 0),
  workload_pids INTEGER NOT NULL CHECK (workload_pids > 0),
  workload_swap_bytes INTEGER NOT NULL CHECK (workload_swap_bytes = 0),
  control_cpu_millis INTEGER NOT NULL CHECK (control_cpu_millis > 0),
  control_memory_bytes INTEGER NOT NULL CHECK (control_memory_bytes > 0),
  control_pids INTEGER NOT NULL CHECK (control_pids > 0),
  control_swap_bytes INTEGER NOT NULL CHECK (control_swap_bytes >= 0),
  headroom_memory_bytes INTEGER NOT NULL CHECK (headroom_memory_bytes >= 0),
  control_memory_low_bytes INTEGER NOT NULL CHECK (control_memory_low_bytes > 0),
  cpu_weight INTEGER NOT NULL CHECK (cpu_weight BETWEEN 1 AND 10000),
  overcommit_numerator INTEGER NOT NULL CHECK (overcommit_numerator > 0),
  overcommit_denominator INTEGER NOT NULL CHECK (overcommit_denominator > 0),
  storage_byte_pool INTEGER NOT NULL CHECK (storage_byte_pool > 0),
  storage_inode_pool INTEGER NOT NULL CHECK (storage_inode_pool > 0),
  psi_cpu_high INTEGER NOT NULL CHECK (psi_cpu_high > 0),
  psi_cpu_low INTEGER NOT NULL CHECK (psi_cpu_low >= 0 AND psi_cpu_low < psi_cpu_high),
  psi_memory_high INTEGER NOT NULL CHECK (psi_memory_high > 0),
  psi_memory_low INTEGER NOT NULL CHECK (psi_memory_low >= 0 AND psi_memory_low < psi_memory_high),
  psi_io_high INTEGER NOT NULL CHECK (psi_io_high > 0),
  psi_io_low INTEGER NOT NULL CHECK (psi_io_low >= 0 AND psi_io_low < psi_io_high),
  psi_sample_ms INTEGER NOT NULL CHECK (psi_sample_ms > 0),
  psi_sustain_ms INTEGER NOT NULL CHECK (psi_sustain_ms > 0),
  psi_recovery_ms INTEGER NOT NULL CHECK (psi_recovery_ms > 0),
  overallocated INTEGER NOT NULL CHECK (overallocated IN (0, 1)),
  created_at TEXT NOT NULL
);

CREATE TRIGGER host_policy_generation_monotonic
BEFORE UPDATE ON host_policy
WHEN NEW.generation < OLD.generation
BEGIN
  SELECT RAISE(ABORT, 'host policy generation decreased');
END;

CREATE TABLE project_budgets (
  project_id TEXT PRIMARY KEY,
  weight INTEGER NOT NULL DEFAULT 1 CHECK (weight > 0),
  budget_generation INTEGER NOT NULL CHECK (budget_generation >= 1),
  cpu_millis INTEGER CHECK (cpu_millis IS NULL OR cpu_millis > 0),
  memory_bytes INTEGER CHECK (memory_bytes IS NULL OR memory_bytes > 0),
  pids INTEGER CHECK (pids IS NULL OR pids > 0),
  swap_bytes INTEGER CHECK (swap_bytes IS NULL OR swap_bytes >= 0),
  storage_bytes INTEGER CHECK (storage_bytes IS NULL OR storage_bytes > 0),
  storage_inodes INTEGER CHECK (storage_inodes IS NULL OR storage_inodes > 0),
  FOREIGN KEY (project_id) REFERENCES projects(id)
);

CREATE TRIGGER project_budgets_generation_monotonic
BEFORE UPDATE ON project_budgets
WHEN NEW.budget_generation < OLD.budget_generation
BEGIN
  SELECT RAISE(ABORT, 'project budget generation decreased');
END;

CREATE TABLE runtime_allocations (
  id TEXT PRIMARY KEY,
  environment_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  runtime_generation INTEGER NOT NULL CHECK (runtime_generation >= 1),
  operation_id TEXT NOT NULL,
  policy_generation INTEGER NOT NULL CHECK (policy_generation >= 1),
  budget_generation INTEGER NOT NULL CHECK (budget_generation >= 1),
  cpu_millis INTEGER NOT NULL CHECK (cpu_millis > 0),
  memory_bytes INTEGER NOT NULL CHECK (memory_bytes > 0),
  pids INTEGER NOT NULL CHECK (pids > 0),
  swap_bytes INTEGER NOT NULL CHECK (swap_bytes >= 0),
  state TEXT NOT NULL CHECK (state IN (
    'RESERVED', 'PROVISIONING', 'ACTIVE', 'RELEASING', 'RECONCILING', 'BLOCKED', 'RELEASED'
  )),
  created_at TEXT NOT NULL,
  UNIQUE (environment_id, runtime_generation),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id),
  FOREIGN KEY (operation_id) REFERENCES operations(id)
);

CREATE TABLE admission_requests (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  environment_id TEXT,
  resource_id TEXT,
  queue TEXT NOT NULL CHECK (queue IN ('runtime', 'storage')),
  class TEXT NOT NULL CHECK (class IN (
    'QUEUED', 'WAITING_CAPACITY', 'WAITING_PRESSURE', 'WAITING_DEPENDENCY',
    'UNSCHEDULABLE', 'ADMITTED', 'CANCELED', 'FAILED'
  )),
  enqueue_seq INTEGER NOT NULL UNIQUE CHECK (enqueue_seq >= 1),
  idempotency_key TEXT NOT NULL,
  fingerprint BLOB NOT NULL,
  cpu_millis INTEGER NOT NULL DEFAULT 0 CHECK (cpu_millis >= 0),
  memory_bytes INTEGER NOT NULL DEFAULT 0 CHECK (memory_bytes >= 0),
  pids INTEGER NOT NULL DEFAULT 0 CHECK (pids >= 0),
  swap_bytes INTEGER NOT NULL DEFAULT 0 CHECK (swap_bytes >= 0),
  storage_bytes INTEGER NOT NULL DEFAULT 0 CHECK (storage_bytes >= 0),
  storage_inodes INTEGER NOT NULL DEFAULT 0 CHECK (storage_inodes >= 0),
  operation_id TEXT,
  created_at TEXT NOT NULL,
  FOREIGN KEY (project_id) REFERENCES projects(id),
  FOREIGN KEY (operation_id) REFERENCES operations(id)
);

CREATE UNIQUE INDEX one_waiting_runtime_request
ON admission_requests(environment_id)
WHERE queue = 'runtime' AND class IN (
  'QUEUED', 'WAITING_CAPACITY', 'WAITING_PRESSURE', 'WAITING_DEPENDENCY', 'UNSCHEDULABLE'
);

CREATE TABLE admission_seq (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  next_seq INTEGER NOT NULL CHECK (next_seq >= 1)
);

INSERT INTO admission_seq (id, next_seq) VALUES (1, 1);

CREATE TABLE enforcement_verdicts (
  id TEXT PRIMARY KEY,
  allocation_id TEXT NOT NULL,
  runtime_generation INTEGER NOT NULL CHECK (runtime_generation >= 1),
  policy_generation INTEGER NOT NULL CHECK (policy_generation >= 1),
  budget_generation INTEGER NOT NULL CHECK (budget_generation >= 1),
  passed INTEGER NOT NULL CHECK (passed IN (0, 1)),
  detail TEXT NOT NULL,
  created_at TEXT NOT NULL,
  FOREIGN KEY (allocation_id) REFERENCES runtime_allocations(id)
);

CREATE TABLE storage_quota_reservations (
  id TEXT PRIMARY KEY,
  resource_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  xfs_projid INTEGER NOT NULL CHECK (xfs_projid > 0),
  byte_quota INTEGER NOT NULL CHECK (byte_quota > 0),
  inode_quota INTEGER NOT NULL CHECK (inode_quota > 0),
  state TEXT NOT NULL CHECK (state IN (
    'RESERVED', 'PROVISIONING', 'ACTIVE', 'RELEASING', 'RECONCILING', 'BLOCKED', 'RELEASED'
  )),
  operation_id TEXT NOT NULL,
  policy_generation INTEGER NOT NULL CHECK (policy_generation >= 1),
  created_at TEXT NOT NULL,
  UNIQUE (xfs_projid),
  FOREIGN KEY (resource_id, project_id) REFERENCES storage_resources(id, project_id),
  FOREIGN KEY (operation_id) REFERENCES operations(id)
);

CREATE UNIQUE INDEX one_open_storage_reservation
ON storage_quota_reservations(resource_id)
WHERE state != 'RELEASED';

ALTER TABLE storage_resources ADD COLUMN xfs_projid INTEGER;

CREATE UNIQUE INDEX storage_resources_xfs_projid
ON storage_resources(xfs_projid)
WHERE xfs_projid IS NOT NULL;

CREATE TABLE xfs_projid_counter (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  next_id INTEGER NOT NULL CHECK (next_id >= 1)
);

INSERT INTO xfs_projid_counter (id, next_id) VALUES (1, 1);
