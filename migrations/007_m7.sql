CREATE TABLE network_resources (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  name TEXT NOT NULL,
  profile TEXT NOT NULL CHECK (profile IN ('INTERNAL', 'INTERNET_ENABLED')),
  state TEXT NOT NULL CHECK (state IN (
    'ALLOCATING', 'PROVISIONING', 'READY', 'RECOVERY_REQUIRED', 'DEGRADED',
    'DELETE_REQUESTED', 'DELETING', 'DELETED'
  )),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  quarantined INTEGER NOT NULL CHECK (quarantined IN (0, 1)),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (project_id) REFERENCES projects(id)
);

CREATE TRIGGER network_resources_no_delete
BEFORE DELETE ON network_resources
BEGIN
  SELECT RAISE(ABORT, 'network resource history cannot be deleted');
END;

CREATE TRIGGER network_resources_project_immutable
BEFORE UPDATE OF project_id ON network_resources
WHEN NEW.project_id != OLD.project_id
BEGIN
  SELECT RAISE(ABORT, 'owning project is immutable');
END;

CREATE TRIGGER network_resource_generation_monotonic
BEFORE UPDATE OF generation ON network_resources
WHEN NEW.generation < OLD.generation
BEGIN
  SELECT RAISE(ABORT, 'network generation cannot decrease');
END;

CREATE TRIGGER network_resource_transition
BEFORE UPDATE OF state ON network_resources
WHEN NOT (
  (OLD.state = 'ALLOCATING' AND NEW.state IN ('PROVISIONING', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'PROVISIONING' AND NEW.state IN ('READY', 'DEGRADED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'READY' AND NEW.state IN ('DELETE_REQUESTED', 'DEGRADED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'DEGRADED' AND NEW.state IN ('READY', 'DELETE_REQUESTED', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'RECOVERY_REQUIRED' AND NEW.state IN ('PROVISIONING', 'READY', 'DEGRADED', 'DELETE_REQUESTED'))
  OR (OLD.state = 'DELETE_REQUESTED' AND NEW.state IN ('DELETING', 'RECOVERY_REQUIRED'))
  OR (OLD.state = 'DELETING' AND NEW.state IN ('DELETED', 'RECOVERY_REQUIRED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted network transition');
END;

CREATE TABLE network_bindings (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('PRIVATE', 'SHARED')),
  state TEXT NOT NULL CHECK (state IN ('ACTIVE', 'REVOKING', 'REMOVED')),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id),
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE UNIQUE INDEX one_private_network_binding
ON network_bindings(network_id)
WHERE role = 'PRIVATE' AND state != 'REMOVED';

CREATE UNIQUE INDEX one_workload_binding
ON network_bindings(environment_id)
WHERE state != 'REMOVED';

CREATE TRIGGER network_bindings_no_delete
BEFORE DELETE ON network_bindings
BEGIN
  SELECT RAISE(ABORT, 'network binding history cannot be deleted');
END;

CREATE TRIGGER network_bindings_project_immutable
BEFORE UPDATE OF project_id ON network_bindings
WHEN NEW.project_id != OLD.project_id
BEGIN
  SELECT RAISE(ABORT, 'owning project is immutable');
END;

CREATE TABLE network_instances (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 1),
  docker_id TEXT NOT NULL,
  subnet TEXT NOT NULL,
  bridge_name TEXT NOT NULL,
  state TEXT NOT NULL,
  operation_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (network_id, generation),
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE TRIGGER network_instance_generation_monotonic
BEFORE UPDATE OF generation ON network_instances
WHEN NEW.generation < OLD.generation
BEGIN
  SELECT RAISE(ABORT, 'instance generation cannot decrease');
END;

CREATE TABLE subnet_allocations (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  start_addr INTEGER NOT NULL,
  end_addr INTEGER NOT NULL CHECK (end_addr >= start_addr),
  prefix INTEGER NOT NULL CHECK (prefix >= 0 AND prefix <= 32),
  state TEXT NOT NULL CHECK (state IN ('RESERVED', 'ALLOCATED', 'RELEASING', 'RELEASED', 'BLOCKED')),
  created_at TEXT NOT NULL,
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE TRIGGER subnet_no_overlap_insert
BEFORE INSERT ON subnet_allocations
WHEN NEW.state != 'RELEASED'
AND EXISTS (
  SELECT 1 FROM subnet_allocations
  WHERE state != 'RELEASED'
    AND NOT (NEW.end_addr < start_addr OR NEW.start_addr > end_addr)
)
BEGIN
  SELECT RAISE(ABORT, 'subnet allocations overlap');
END;

CREATE TRIGGER subnet_no_overlap_update
BEFORE UPDATE OF start_addr, end_addr, state ON subnet_allocations
WHEN NEW.state != 'RELEASED'
AND EXISTS (
  SELECT 1 FROM subnet_allocations
  WHERE id != NEW.id
    AND state != 'RELEASED'
    AND NOT (NEW.end_addr < start_addr OR NEW.start_addr > end_addr)
)
BEGIN
  SELECT RAISE(ABORT, 'subnet allocations overlap');
END;

CREATE TRIGGER subnet_transition
BEFORE UPDATE OF state ON subnet_allocations
WHEN NOT (
  (OLD.state = 'RESERVED' AND NEW.state IN ('ALLOCATED', 'RELEASING', 'BLOCKED'))
  OR (OLD.state = 'ALLOCATED' AND NEW.state IN ('RELEASING', 'BLOCKED'))
  OR (OLD.state = 'RELEASING' AND NEW.state IN ('RELEASED', 'BLOCKED'))
  OR (OLD.state = 'BLOCKED' AND NEW.state = 'RELEASING')
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted subnet transition');
END;

CREATE TABLE network_attachments (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  runtime_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 1),
  state TEXT NOT NULL CHECK (state IN (
    'PREPARING', 'CREATING_RUNTIME', 'VERIFYING', 'ATTACHED',
    'DETACHING', 'DETACHED_VERIFIED', 'UNKNOWN'
  )),
  created_at TEXT NOT NULL,
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id),
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE TRIGGER network_attachment_transition
BEFORE UPDATE OF state ON network_attachments
WHEN NOT (
  (OLD.state = 'PREPARING' AND NEW.state IN ('CREATING_RUNTIME', 'UNKNOWN'))
  OR (OLD.state = 'CREATING_RUNTIME' AND NEW.state IN ('VERIFYING', 'UNKNOWN'))
  OR (OLD.state = 'VERIFYING' AND NEW.state IN ('ATTACHED', 'UNKNOWN'))
  OR (OLD.state = 'ATTACHED' AND NEW.state IN ('DETACHING', 'UNKNOWN'))
  OR (OLD.state = 'DETACHING' AND NEW.state IN ('DETACHED_VERIFIED', 'UNKNOWN'))
  OR (OLD.state = 'UNKNOWN' AND NEW.state IN ('PREPARING', 'DETACHED_VERIFIED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted attachment transition');
END;

CREATE TABLE network_alias_reservations (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  normalized_alias TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('RESERVED', 'RELEASED')),
  created_at TEXT NOT NULL,
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id)
);

CREATE UNIQUE INDEX one_alias_per_network
ON network_alias_reservations(network_id, normalized_alias)
WHERE state != 'RELEASED';

CREATE TABLE service_definitions (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  port INTEGER NOT NULL CHECK (port > 0 AND port < 65536),
  protocol TEXT NOT NULL,
  path TEXT NOT NULL,
  created_at TEXT NOT NULL,
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id),
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE TABLE service_endpoints (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  definition_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 1),
  address TEXT NOT NULL,
  observation TEXT NOT NULL CHECK (observation IN (
    'UNBOUND', 'STOPPED', 'STARTING', 'REACHABLE', 'READY', 'UNHEALTHY', 'UNKNOWN'
  )),
  updated_at TEXT NOT NULL,
  FOREIGN KEY (definition_id) REFERENCES service_definitions(id),
  FOREIGN KEY (project_id) REFERENCES projects(id)
);

CREATE TABLE policy_instances (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 1),
  digest TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('PENDING', 'VERIFIED', 'REJECTED')),
  created_at TEXT NOT NULL,
  UNIQUE (network_id, generation),
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);
