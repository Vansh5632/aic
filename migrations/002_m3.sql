ALTER TABLE environments ADD COLUMN desired_image TEXT;
ALTER TABLE environments ADD COLUMN desired_cpu_millis INTEGER CHECK (desired_cpu_millis > 0);
ALTER TABLE environments ADD COLUMN desired_memory_bytes INTEGER CHECK (desired_memory_bytes > 0);
ALTER TABLE environments ADD COLUMN desired_pids INTEGER CHECK (desired_pids > 0);

ALTER TABLE runtime_instances ADD COLUMN container_id TEXT;
ALTER TABLE runtime_instances ADD COLUMN launcher_instance_id TEXT;

ALTER TABLE jobs ADD COLUMN launch_spec BLOB;
ALTER TABLE jobs ADD COLUMN log_max_bytes INTEGER CHECK (log_max_bytes > 0);

CREATE TABLE runtime_configs (
  runtime_instance_id TEXT PRIMARY KEY,
  image_ref TEXT NOT NULL,
  resolved_image_id TEXT NOT NULL,
  cpu_millis INTEGER NOT NULL CHECK (cpu_millis > 0),
  memory_bytes INTEGER NOT NULL CHECK (memory_bytes > 0),
  pids INTEGER NOT NULL CHECK (pids > 0),
  FOREIGN KEY (runtime_instance_id) REFERENCES runtime_instances(id)
);

CREATE TRIGGER runtime_configs_no_update
BEFORE UPDATE ON runtime_configs
BEGIN
  SELECT RAISE(ABORT, 'runtime configuration snapshot is immutable');
END;

CREATE TRIGGER runtime_configs_no_delete
BEFORE DELETE ON runtime_configs
BEGIN
  SELECT RAISE(ABORT, 'runtime configuration snapshot cannot be deleted');
END;

CREATE TABLE terminations (
  operation_id TEXT PRIMARY KEY,
  job_id TEXT NOT NULL,
  reason TEXT NOT NULL CHECK (reason IN ('CANCEL', 'TIMEOUT')),
  job_cancel_grace_ms INTEGER NOT NULL CHECK (job_cancel_grace_ms >= 0),
  runtime_stop_grace_ms INTEGER NOT NULL CHECK (runtime_stop_grace_ms >= 0),
  termination_verify_ms INTEGER NOT NULL CHECK (termination_verify_ms >= 0),
  job_cancel_deadline TEXT NOT NULL,
  runtime_stop_deadline TEXT NOT NULL,
  verify_deadline TEXT NOT NULL,
  created_at TEXT NOT NULL,
  FOREIGN KEY (operation_id) REFERENCES operations(id),
  FOREIGN KEY (job_id) REFERENCES jobs(id)
);

CREATE TRIGGER terminations_no_update
BEFORE UPDATE ON terminations
BEGIN
  SELECT RAISE(ABORT, 'termination record is immutable');
END;

CREATE TRIGGER terminations_no_delete
BEFORE DELETE ON terminations
BEGIN
  SELECT RAISE(ABORT, 'termination record cannot be deleted');
END;

CREATE UNIQUE INDEX environments_name_per_project
ON environments(project_id, name)
WHERE NOT (desired_state = 'DELETED' AND observed_state = 'ABSENT');
