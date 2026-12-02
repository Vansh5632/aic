ALTER TABLE runtime_instances ADD COLUMN sidecar_container_id TEXT;
ALTER TABLE runtime_instances ADD COLUMN sidecar_cert_serial TEXT;
ALTER TABLE runtime_instances ADD COLUMN sidecar_cert_not_after TEXT;

CREATE TABLE supervisor_sessions (
  runtime_instance_id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  epoch INTEGER NOT NULL CHECK (epoch >= 1),
  supervisor_instance_id TEXT NOT NULL,
  connected INTEGER NOT NULL CHECK (connected IN (0, 1)),
  updated_at TEXT NOT NULL,
  FOREIGN KEY (runtime_instance_id) REFERENCES runtime_instances(id)
);

CREATE TRIGGER supervisor_epoch_monotonic
BEFORE UPDATE OF epoch ON supervisor_sessions
WHEN NEW.epoch < OLD.epoch
BEGIN
  SELECT RAISE(ABORT, 'supervisor epoch cannot decrease');
END;
