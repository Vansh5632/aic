CREATE TABLE storage_resources (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('SOURCE_TREE', 'DATA')),
  state TEXT NOT NULL CHECK (state IN (
    'PROVISIONING', 'READY', 'PROVISION_FAILED', 'DELETE_REQUESTED',
    'QUARANTINED', 'PURGED', 'RECOVERY_REQUIRED'
  )),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  backend_object_id TEXT NOT NULL,
  owner_uid INTEGER NOT NULL,
  owner_gid INTEGER NOT NULL,
  identity_dev INTEGER,
  identity_ino INTEGER,
  payload_dev INTEGER,
  payload_ino INTEGER,
  deletion_operation_id TEXT,
  purged_at TEXT,
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (project_id) REFERENCES projects(id)
);

CREATE TRIGGER storage_resources_no_delete
BEFORE DELETE ON storage_resources
BEGIN
  SELECT RAISE(ABORT, 'storage resource history cannot be deleted');
END;

CREATE TRIGGER storage_resources_project_immutable
BEFORE UPDATE OF project_id ON storage_resources
WHEN NEW.project_id != OLD.project_id
BEGIN
  SELECT RAISE(ABORT, 'owning project is immutable');
END;

CREATE TRIGGER storage_resource_generation_monotonic
BEFORE UPDATE OF generation ON storage_resources
WHEN NEW.generation < OLD.generation
BEGIN
  SELECT RAISE(ABORT, 'resource generation cannot decrease');
END;

CREATE TRIGGER storage_resource_transition
BEFORE UPDATE OF state ON storage_resources
WHEN NOT (
  (OLD.state = 'PROVISIONING' AND NEW.state IN ('READY', 'PROVISION_FAILED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'READY' AND NEW.state IN ('DELETE_REQUESTED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'DELETE_REQUESTED' AND NEW.state IN ('QUARANTINED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'QUARANTINED' AND NEW.state IN ('PURGED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'RECOVERY_REQUIRED' AND NEW.state IN ('READY', 'QUARANTINED', 'PURGED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted storage resource transition');
END;

CREATE TABLE storage_bindings (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  resource_id TEXT NOT NULL,
  mount_target TEXT NOT NULL,
  access_mode TEXT NOT NULL CHECK (access_mode IN ('READ_ONLY', 'EXCLUSIVE_RW')),
  state TEXT NOT NULL CHECK (state IN ('ACTIVE', 'REVOKING', 'REMOVED')),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id),
  FOREIGN KEY (resource_id, project_id) REFERENCES storage_resources(id, project_id)
);

CREATE UNIQUE INDEX one_exclusive_writer
ON storage_bindings(resource_id)
WHERE access_mode = 'EXCLUSIVE_RW' AND state IN ('ACTIVE', 'REVOKING');

CREATE UNIQUE INDEX one_target_per_environment
ON storage_bindings(environment_id, mount_target)
WHERE state != 'REMOVED';

CREATE TRIGGER storage_binding_matrix
BEFORE INSERT ON storage_bindings
WHEN NEW.state IN ('ACTIVE', 'REVOKING')
AND EXISTS (
  SELECT 1 FROM storage_bindings
  WHERE resource_id = NEW.resource_id
    AND state IN ('ACTIVE', 'REVOKING')
    AND access_mode != NEW.access_mode
)
BEGIN
  SELECT RAISE(ABORT, 'mixed read-only and writable bindings');
END;

CREATE TRIGGER storage_bindings_no_delete
BEFORE DELETE ON storage_bindings
BEGIN
  SELECT RAISE(ABORT, 'storage binding history cannot be deleted');
END;

CREATE TRIGGER storage_binding_transition
BEFORE UPDATE OF state ON storage_bindings
WHEN NOT (
  (OLD.state = 'ACTIVE' AND NEW.state = 'REVOKING')
  OR (OLD.state = 'REVOKING' AND NEW.state = 'REMOVED')
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted storage binding transition');
END;

CREATE TRIGGER storage_binding_removed_immutable
BEFORE UPDATE OF mount_target ON storage_bindings
WHEN OLD.state = 'REMOVED'
BEGIN
  SELECT RAISE(ABORT, 'removed binding is immutable');
END;

CREATE TABLE mount_plans (
  runtime_instance_id TEXT PRIMARY KEY,
  generation INTEGER NOT NULL,
  plan_hash BLOB NOT NULL,
  created_at TEXT NOT NULL,
  FOREIGN KEY (runtime_instance_id) REFERENCES runtime_instances(id)
);

CREATE TABLE mount_plan_entries (
  runtime_instance_id TEXT NOT NULL,
  binding_id TEXT NOT NULL,
  resource_id TEXT NOT NULL,
  source TEXT NOT NULL,
  destination TEXT NOT NULL,
  read_only INTEGER NOT NULL CHECK (read_only IN (0, 1)),
  payload_dev INTEGER NOT NULL,
  payload_ino INTEGER NOT NULL,
  PRIMARY KEY (runtime_instance_id, binding_id),
  FOREIGN KEY (runtime_instance_id) REFERENCES mount_plans(runtime_instance_id),
  FOREIGN KEY (binding_id) REFERENCES storage_bindings(id)
);

CREATE TRIGGER mount_plans_no_update
BEFORE UPDATE ON mount_plans
BEGIN
  SELECT RAISE(ABORT, 'mount plan is immutable');
END;

CREATE TRIGGER mount_plans_no_delete
BEFORE DELETE ON mount_plans
BEGIN
  SELECT RAISE(ABORT, 'mount plan is immutable');
END;

CREATE TRIGGER mount_plan_entries_no_update
BEFORE UPDATE ON mount_plan_entries
BEGIN
  SELECT RAISE(ABORT, 'mount plan is immutable');
END;

CREATE TRIGGER mount_plan_entries_no_delete
BEFORE DELETE ON mount_plan_entries
BEGIN
  SELECT RAISE(ABORT, 'mount plan is immutable');
END;

CREATE TABLE mount_instances (
  runtime_instance_id TEXT NOT NULL,
  binding_id TEXT NOT NULL,
  generation INTEGER NOT NULL,
  access TEXT NOT NULL CHECK (access IN ('VERIFIED_RO', 'VERIFIED_RW', 'UNKNOWN', 'DETACHED_VERIFIED')),
  observed_at TEXT NOT NULL,
  PRIMARY KEY (runtime_instance_id, binding_id),
  FOREIGN KEY (runtime_instance_id) REFERENCES runtime_instances(id),
  FOREIGN KEY (binding_id) REFERENCES storage_bindings(id)
);

CREATE TRIGGER mount_instance_access
BEFORE UPDATE OF access ON mount_instances
WHEN NOT (
  (OLD.access = 'UNKNOWN' AND NEW.access IN ('VERIFIED_RO', 'VERIFIED_RW', 'DETACHED_VERIFIED'))
  OR (OLD.access IN ('VERIFIED_RO', 'VERIFIED_RW') AND NEW.access = 'DETACHED_VERIFIED')
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted mount access transition');
END;

CREATE TRIGGER mount_instances_no_delete
BEFORE DELETE ON mount_instances
BEGIN
  SELECT RAISE(ABORT, 'mount instance history cannot be deleted');
END;
