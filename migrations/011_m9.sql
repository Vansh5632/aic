-- M9 backup, restore, and the maintenance barrier.

CREATE TABLE maintenance_barrier (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  closed INTEGER NOT NULL CHECK (closed IN (0, 1)),
  export_id TEXT,
  updated_at TEXT NOT NULL
);

INSERT INTO maintenance_barrier (id, closed, export_id, updated_at)
VALUES (1, 0, NULL, datetime('now'));

CREATE TABLE restore_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  pending INTEGER NOT NULL CHECK (pending IN (0, 1)),
  export_id TEXT,
  updated_at TEXT NOT NULL
);

INSERT INTO restore_state (id, pending, export_id, updated_at)
VALUES (1, 0, NULL, datetime('now'));

CREATE TABLE backup_exports (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  state TEXT NOT NULL CHECK (state IN ('CAPTURING', 'VERIFYING', 'AVAILABLE', 'FAILED')),
  operation_id TEXT NOT NULL,
  accept_missing TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  finished_at TEXT,
  file_count INTEGER NOT NULL DEFAULT 0 CHECK (file_count >= 0),
  byte_count INTEGER NOT NULL DEFAULT 0 CHECK (byte_count >= 0),
  failure TEXT NOT NULL DEFAULT '',
  FOREIGN KEY (operation_id) REFERENCES operations(id)
);

CREATE TRIGGER backup_export_starts_capturing
BEFORE INSERT ON backup_exports
WHEN NEW.state != 'CAPTURING'
BEGIN
  SELECT RAISE(ABORT, 'backup export starts capturing');
END;

CREATE TRIGGER backup_export_transition
BEFORE UPDATE OF state ON backup_exports
WHEN NOT (
  (OLD.state = 'CAPTURING' AND NEW.state IN ('VERIFYING', 'FAILED'))
  OR (OLD.state = 'VERIFYING' AND NEW.state IN ('AVAILABLE', 'FAILED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted backup export transition');
END;

CREATE TRIGGER backup_export_terminal_immutable
BEFORE UPDATE OF state ON backup_exports
WHEN OLD.state IN ('AVAILABLE', 'FAILED')
BEGIN
  SELECT RAISE(ABORT, 'terminal backup export is immutable');
END;

CREATE TRIGGER operations_barrier_insert
BEFORE INSERT ON operations
WHEN (SELECT closed FROM maintenance_barrier WHERE id = 1) = 1
  AND NOT (
    NEW.operation_type = 'BACKUP_EXPORT'
    AND NEW.id = (SELECT export_id FROM maintenance_barrier WHERE id = 1)
  )
BEGIN
  SELECT RAISE(ABORT, 'maintenance barrier is closed');
END;

CREATE TRIGGER operations_barrier_executing
BEFORE UPDATE OF state ON operations
WHEN NEW.state = 'EXECUTING'
  AND (SELECT closed FROM maintenance_barrier WHERE id = 1) = 1
  AND NOT (
    NEW.operation_type = 'BACKUP_EXPORT'
    AND NEW.id = (SELECT export_id FROM maintenance_barrier WHERE id = 1)
  )
BEGIN
  SELECT RAISE(ABORT, 'maintenance barrier is closed');
END;
