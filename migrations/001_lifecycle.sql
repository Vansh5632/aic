CREATE TABLE workspaces (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE projects (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  name TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (workspace_id, id),
  FOREIGN KEY (workspace_id) REFERENCES workspaces(id)
);

CREATE TABLE environments (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  name TEXT NOT NULL,
  desired_state TEXT NOT NULL CHECK (desired_state IN ('RUNNING', 'STOPPED', 'DELETED')),
  desired_revision INTEGER NOT NULL CHECK (desired_revision >= 1),
  observed_state TEXT NOT NULL CHECK (observed_state IN (
    'ABSENT', 'CREATING', 'STARTING', 'RUNNING', 'STOPPING', 'STOPPED', 'ERROR', 'UNKNOWN'
  )),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (workspace_id, project_id) REFERENCES projects(workspace_id, id)
);

CREATE TABLE runtime_instances (
  id TEXT PRIMARY KEY,
  environment_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 1),
  created_at TEXT NOT NULL,
  UNIQUE (environment_id, generation),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id)
);

CREATE TABLE jobs (
  id TEXT PRIMARY KEY,
  environment_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  status TEXT NOT NULL CHECK (status IN (
    'PENDING', 'STARTING', 'RUNNING', 'CANCELING',
    'SUCCEEDED', 'FAILED', 'CANCELED', 'TIMED_OUT', 'LOST'
  )),
  termination_reason TEXT CHECK (termination_reason IS NULL OR termination_reason IN ('CANCEL', 'TIMEOUT')),
  exit_code INTEGER,
  revision INTEGER NOT NULL CHECK (revision >= 1),
  created_at TEXT NOT NULL,
  started_at TEXT,
  finished_at TEXT,
  UNIQUE (id, project_id),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id)
);

CREATE UNIQUE INDEX one_active_job_per_env
ON jobs(environment_id)
WHERE status IN ('PENDING', 'STARTING', 'RUNNING', 'CANCELING');

CREATE TABLE attempts (
  id TEXT PRIMARY KEY,
  job_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  runtime_generation INTEGER,
  process_observed INTEGER NOT NULL DEFAULT 0 CHECK (process_observed IN (0, 1)),
  created_at TEXT NOT NULL,
  FOREIGN KEY (job_id, project_id) REFERENCES jobs(id, project_id),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id)
);

CREATE TABLE sessions (
  runtime_instance_id TEXT PRIMARY KEY,
  epoch INTEGER NOT NULL CHECK (epoch >= 1),
  updated_at TEXT NOT NULL,
  FOREIGN KEY (runtime_instance_id) REFERENCES runtime_instances(id)
);

CREATE TABLE operations (
  id TEXT PRIMARY KEY,
  scope_type TEXT NOT NULL,
  scope_id TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  fingerprint BLOB NOT NULL,
  payload BLOB NOT NULL,
  state TEXT NOT NULL CHECK (state IN (
    'PENDING', 'EXECUTING', 'UNCERTAIN', 'SUCCEEDED', 'FAILED', 'ABORTED'
  )),
  operation_type TEXT NOT NULL,
  target_id TEXT NOT NULL,
  revision INTEGER NOT NULL CHECK (revision >= 1),
  created_at TEXT NOT NULL,
  UNIQUE (scope_type, scope_id, idempotency_key)
);

CREATE TABLE operation_attempts (
  id TEXT PRIMARY KEY,
  operation_id TEXT NOT NULL,
  attempt_number INTEGER NOT NULL CHECK (attempt_number >= 1),
  started_at TEXT NOT NULL,
  finished_at TEXT,
  outcome TEXT,
  UNIQUE (operation_id, attempt_number),
  FOREIGN KEY (operation_id) REFERENCES operations(id)
);

CREATE TABLE recovery_findings (
  id TEXT PRIMARY KEY,
  job_id TEXT NOT NULL,
  attempt_id TEXT NOT NULL,
  source TEXT NOT NULL,
  finding TEXT NOT NULL,
  exhausted INTEGER NOT NULL CHECK (exhausted IN (0, 1)),
  created_at TEXT NOT NULL,
  FOREIGN KEY (job_id) REFERENCES jobs(id),
  FOREIGN KEY (attempt_id) REFERENCES attempts(id)
);

CREATE TRIGGER runtime_generation_monotonic
BEFORE INSERT ON runtime_instances
WHEN NEW.generation <= COALESCE(
  (SELECT MAX(generation) FROM runtime_instances WHERE environment_id = NEW.environment_id),
  0
)
BEGIN
  SELECT RAISE(ABORT, 'runtime generation cannot be reused');
END;

CREATE TRIGGER session_epoch_monotonic
BEFORE UPDATE OF epoch ON sessions
WHEN NEW.epoch < OLD.epoch
BEGIN
  SELECT RAISE(ABORT, 'session epoch cannot decrease');
END;

CREATE TRIGGER jobs_terminal_immutable
BEFORE UPDATE OF status ON jobs
WHEN OLD.status IN ('SUCCEEDED', 'FAILED', 'CANCELED', 'TIMED_OUT', 'LOST')
BEGIN
  SELECT RAISE(ABORT, 'terminal job outcome is immutable');
END;

CREATE TRIGGER operations_terminal_immutable
BEFORE UPDATE OF state ON operations
WHEN OLD.state IN ('SUCCEEDED', 'FAILED', 'ABORTED')
BEGIN
  SELECT RAISE(ABORT, 'terminal operation outcome is immutable');
END;

CREATE TRIGGER jobs_no_delete
BEFORE DELETE ON jobs
BEGIN
  SELECT RAISE(ABORT, 'job history cannot be deleted');
END;

CREATE TRIGGER attempts_no_delete
BEFORE DELETE ON attempts
BEGIN
  SELECT RAISE(ABORT, 'attempt history cannot be deleted');
END;

CREATE TRIGGER operations_no_delete
BEFORE DELETE ON operations
BEGIN
  SELECT RAISE(ABORT, 'operation history cannot be deleted');
END;

CREATE TRIGGER operation_attempts_no_delete
BEFORE DELETE ON operation_attempts
BEGIN
  SELECT RAISE(ABORT, 'operation attempt history cannot be deleted');
END;

CREATE TRIGGER recovery_findings_no_delete
BEFORE DELETE ON recovery_findings
BEGIN
  SELECT RAISE(ABORT, 'recovery findings cannot be deleted');
END;
