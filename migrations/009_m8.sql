-- M8 exposure gateway. Port pool and drain deadline stay daemon configuration.

CREATE UNIQUE INDEX service_definitions_id_project
ON service_definitions(id, project_id);

CREATE UNIQUE INDEX service_endpoints_id_project
ON service_endpoints(id, project_id);

CREATE UNIQUE INDEX network_attachments_id_project
ON network_attachments(id, project_id);

CREATE TABLE installation_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  installation_epoch INTEGER NOT NULL CHECK (installation_epoch >= 1),
  updated_at TEXT NOT NULL
);

INSERT INTO installation_state (id, installation_epoch, updated_at)
VALUES (1, 1, datetime('now'));

CREATE TRIGGER installation_epoch_monotonic
BEFORE UPDATE OF installation_epoch ON installation_state
WHEN NEW.installation_epoch < OLD.installation_epoch
BEGIN
  SELECT RAISE(ABORT, 'installation epoch cannot decrease');
END;

CREATE TABLE gateway_sessions (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  session_epoch INTEGER NOT NULL CHECK (session_epoch >= 1),
  gateway_instance_id TEXT NOT NULL,
  peer_pid INTEGER NOT NULL DEFAULT 0,
  connected INTEGER NOT NULL CHECK (connected IN (0, 1)),
  updated_at TEXT NOT NULL
);

CREATE TRIGGER gateway_session_epoch_monotonic
BEFORE UPDATE OF session_epoch ON gateway_sessions
WHEN NEW.session_epoch < OLD.session_epoch
BEGIN
  SELECT RAISE(ABORT, 'gateway session epoch cannot decrease');
END;

CREATE TABLE service_exposures (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  environment_id TEXT NOT NULL,
  definition_id TEXT NOT NULL,
  network_id TEXT NOT NULL,
  alias TEXT NOT NULL,
  mode TEXT NOT NULL CHECK (mode = 'TCP_FORWARD'),
  scope TEXT NOT NULL CHECK (scope = 'LOCAL_ONLY'),
  desired_state TEXT NOT NULL CHECK (desired_state IN ('ENABLED', 'DISABLED', 'DELETE_REQUESTED')),
  observed_state TEXT NOT NULL CHECK (observed_state IN (
    'PROVISIONING', 'LISTENING', 'ACTIVE', 'UNAVAILABLE', 'DRAINING',
    'CLOSING', 'CLOSED', 'RECOVERY_REQUIRED', 'PORT_CONFLICT'
  )),
  generation INTEGER NOT NULL CHECK (generation >= 1),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (definition_id, project_id) REFERENCES service_definitions(id, project_id),
  FOREIGN KEY (environment_id, project_id) REFERENCES environments(id, project_id),
  FOREIGN KEY (network_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE UNIQUE INDEX one_live_exposure_per_definition
ON service_exposures(definition_id)
WHERE desired_state != 'DELETE_REQUESTED' AND observed_state != 'CLOSED';

CREATE TRIGGER service_exposures_no_delete
BEFORE DELETE ON service_exposures
BEGIN
  SELECT RAISE(ABORT, 'service exposure history cannot be deleted');
END;

CREATE TRIGGER service_exposure_generation_monotonic
BEFORE UPDATE OF generation ON service_exposures
WHEN NEW.generation < OLD.generation
BEGIN
  SELECT RAISE(ABORT, 'exposure generation cannot decrease');
END;

CREATE TRIGGER service_exposure_desired_transition
BEFORE UPDATE OF desired_state ON service_exposures
WHEN NOT (
  (OLD.desired_state = 'ENABLED' AND NEW.desired_state IN ('DISABLED', 'DELETE_REQUESTED'))
  OR (OLD.desired_state = 'DISABLED' AND NEW.desired_state IN ('ENABLED', 'DELETE_REQUESTED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted exposure desired transition');
END;

CREATE TRIGGER service_exposure_observed_transition
BEFORE UPDATE OF observed_state ON service_exposures
WHEN NOT (
  (OLD.observed_state = 'PROVISIONING' AND NEW.observed_state IN (
    'LISTENING', 'UNAVAILABLE', 'PORT_CONFLICT', 'RECOVERY_REQUIRED', 'CLOSING'
  ))
  OR (OLD.observed_state = 'LISTENING' AND NEW.observed_state IN (
    'ACTIVE', 'UNAVAILABLE', 'DRAINING', 'CLOSING', 'PORT_CONFLICT', 'RECOVERY_REQUIRED'
  ))
  OR (OLD.observed_state = 'ACTIVE' AND NEW.observed_state IN (
    'LISTENING', 'UNAVAILABLE', 'DRAINING', 'CLOSING', 'PORT_CONFLICT', 'RECOVERY_REQUIRED'
  ))
  OR (OLD.observed_state = 'UNAVAILABLE' AND NEW.observed_state IN (
    'LISTENING', 'ACTIVE', 'DRAINING', 'CLOSING', 'PORT_CONFLICT', 'RECOVERY_REQUIRED'
  ))
  OR (OLD.observed_state = 'DRAINING' AND NEW.observed_state IN (
    'LISTENING', 'UNAVAILABLE', 'CLOSING', 'RECOVERY_REQUIRED'
  ))
  OR (OLD.observed_state = 'CLOSING' AND NEW.observed_state IN ('CLOSED', 'RECOVERY_REQUIRED'))
  OR (OLD.observed_state = 'PORT_CONFLICT' AND NEW.observed_state IN (
    'LISTENING', 'CLOSING', 'RECOVERY_REQUIRED'
  ))
  OR (OLD.observed_state = 'RECOVERY_REQUIRED' AND NEW.observed_state IN (
    'PROVISIONING', 'LISTENING', 'UNAVAILABLE', 'DRAINING', 'CLOSING', 'PORT_CONFLICT', 'CLOSED'
  ))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted exposure observed transition');
END;

CREATE TABLE listener_reservations (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  exposure_id TEXT NOT NULL,
  bind_addr TEXT NOT NULL CHECK (bind_addr = '127.0.0.1'),
  host_port INTEGER NOT NULL CHECK (host_port > 0 AND host_port < 65536),
  published INTEGER NOT NULL CHECK (published IN (0, 1)),
  state TEXT NOT NULL CHECK (state IN (
    'RESERVED', 'BINDING', 'BOUND', 'PORT_CONFLICT', 'RELEASING', 'RELEASED', 'UNKNOWN'
  )),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (exposure_id, project_id) REFERENCES service_exposures(id, project_id)
);

CREATE UNIQUE INDEX one_live_listener_port
ON listener_reservations(bind_addr, host_port)
WHERE state != 'RELEASED';

CREATE UNIQUE INDEX one_live_listener_per_exposure
ON listener_reservations(exposure_id)
WHERE state != 'RELEASED';

CREATE TRIGGER listener_reservations_no_delete
BEFORE DELETE ON listener_reservations
BEGIN
  SELECT RAISE(ABORT, 'listener reservation history cannot be deleted');
END;

CREATE TRIGGER listener_reservation_transition
BEFORE UPDATE OF state ON listener_reservations
WHEN NOT (
  (OLD.state = 'RESERVED' AND NEW.state IN ('BINDING', 'PORT_CONFLICT', 'RELEASING', 'UNKNOWN'))
  OR (OLD.state = 'BINDING' AND NEW.state IN ('BOUND', 'PORT_CONFLICT', 'UNKNOWN'))
  OR (OLD.state = 'BOUND' AND NEW.state IN ('RELEASING', 'PORT_CONFLICT', 'UNKNOWN'))
  OR (OLD.state = 'PORT_CONFLICT' AND NEW.state IN ('BINDING', 'RELEASING', 'UNKNOWN'))
  OR (OLD.state = 'RELEASING' AND NEW.state IN ('RELEASED', 'UNKNOWN'))
  OR (OLD.state = 'UNKNOWN' AND NEW.state IN (
    'BINDING', 'BOUND', 'PORT_CONFLICT', 'RELEASING', 'RELEASED'
  ))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted listener reservation transition');
END;

CREATE TABLE exposure_routes (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  exposure_id TEXT NOT NULL,
  endpoint_id TEXT NOT NULL,
  attachment_id TEXT NOT NULL,
  reservation_id TEXT NOT NULL,
  route_generation INTEGER NOT NULL CHECK (route_generation >= 1),
  exposure_generation INTEGER NOT NULL CHECK (exposure_generation >= 1),
  service_generation INTEGER NOT NULL CHECK (service_generation >= 1),
  binding_generation INTEGER NOT NULL CHECK (binding_generation >= 1),
  network_generation INTEGER NOT NULL CHECK (network_generation >= 1),
  runtime_generation INTEGER NOT NULL CHECK (runtime_generation >= 1),
  installation_epoch INTEGER NOT NULL CHECK (installation_epoch >= 1),
  gateway_session_epoch INTEGER NOT NULL CHECK (gateway_session_epoch >= 1),
  upstream_ipv4 TEXT NOT NULL,
  upstream_port INTEGER NOT NULL CHECK (upstream_port > 0 AND upstream_port < 65536),
  state TEXT NOT NULL CHECK (state IN (
    'PENDING', 'INSTALLING', 'ACTIVE', 'DRAINING', 'REVOKING', 'REVOKED', 'UNKNOWN'
  )),
  active_connections INTEGER NOT NULL DEFAULT 0 CHECK (active_connections >= 0),
  in_flight_dials INTEGER NOT NULL DEFAULT 0 CHECK (in_flight_dials >= 0),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (exposure_id, project_id) REFERENCES service_exposures(id, project_id),
  FOREIGN KEY (endpoint_id, project_id) REFERENCES service_endpoints(id, project_id),
  FOREIGN KEY (attachment_id, project_id) REFERENCES network_attachments(id, project_id),
  FOREIGN KEY (reservation_id, project_id) REFERENCES listener_reservations(id, project_id)
);

CREATE UNIQUE INDEX one_active_route_per_exposure
ON exposure_routes(exposure_id)
WHERE state IN ('PENDING', 'INSTALLING', 'ACTIVE', 'DRAINING', 'REVOKING', 'UNKNOWN');

CREATE TRIGGER exposure_routes_no_delete
BEFORE DELETE ON exposure_routes
BEGIN
  SELECT RAISE(ABORT, 'exposure route history cannot be deleted');
END;

CREATE TRIGGER exposure_route_transition
BEFORE UPDATE OF state ON exposure_routes
WHEN NOT (
  (OLD.state = 'PENDING' AND NEW.state IN ('INSTALLING', 'REVOKING', 'UNKNOWN'))
  OR (OLD.state = 'INSTALLING' AND NEW.state IN ('ACTIVE', 'REVOKING', 'UNKNOWN'))
  OR (OLD.state = 'ACTIVE' AND NEW.state IN ('DRAINING', 'REVOKING', 'UNKNOWN'))
  OR (OLD.state = 'DRAINING' AND NEW.state IN ('REVOKING', 'REVOKED', 'UNKNOWN'))
  OR (OLD.state = 'REVOKING' AND NEW.state IN ('REVOKED', 'UNKNOWN'))
  OR (OLD.state = 'UNKNOWN' AND NEW.state IN ('INSTALLING', 'ACTIVE', 'DRAINING', 'REVOKING', 'REVOKED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted exposure route transition');
END;

CREATE TABLE gateway_destination_grants (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  exposure_route_id TEXT NOT NULL,
  bridge TEXT NOT NULL,
  veth_index INTEGER NOT NULL CHECK (veth_index > 0),
  mac TEXT NOT NULL,
  ipv4 TEXT NOT NULL,
  port INTEGER NOT NULL CHECK (port > 0 AND port < 65536),
  state TEXT NOT NULL CHECK (state IN ('PENDING', 'VERIFIED', 'REVOKING', 'REMOVED', 'UNKNOWN')),
  created_at TEXT NOT NULL,
  UNIQUE (id, project_id),
  FOREIGN KEY (exposure_route_id, project_id) REFERENCES exposure_routes(id, project_id)
);

CREATE UNIQUE INDEX one_live_grant_per_route
ON gateway_destination_grants(exposure_route_id)
WHERE state != 'REMOVED';

CREATE TRIGGER gateway_destination_grants_no_delete
BEFORE DELETE ON gateway_destination_grants
BEGIN
  SELECT RAISE(ABORT, 'gateway destination grant history cannot be deleted');
END;

CREATE TRIGGER gateway_grant_transition
BEFORE UPDATE OF state ON gateway_destination_grants
WHEN NOT (
  (OLD.state = 'PENDING' AND NEW.state IN ('VERIFIED', 'REVOKING', 'UNKNOWN'))
  OR (OLD.state = 'VERIFIED' AND NEW.state IN ('REVOKING', 'UNKNOWN'))
  OR (OLD.state = 'REVOKING' AND NEW.state IN ('REMOVED', 'UNKNOWN'))
  OR (OLD.state = 'UNKNOWN' AND NEW.state IN ('VERIFIED', 'REVOKING', 'REMOVED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted gateway grant transition');
END;

CREATE TABLE exposure_drains (
  operation_id TEXT PRIMARY KEY,
  environment_id TEXT NOT NULL,
  runtime_generation INTEGER NOT NULL CHECK (runtime_generation >= 1),
  mode TEXT NOT NULL CHECK (mode IN ('PLANNED', 'EMERGENCY')),
  drain_deadline_ms INTEGER NOT NULL CHECK (drain_deadline_ms >= 0),
  drain_deadline_at TEXT NOT NULL,
  created_at TEXT NOT NULL,
  FOREIGN KEY (operation_id) REFERENCES operations(id),
  FOREIGN KEY (environment_id) REFERENCES environments(id)
);

CREATE TRIGGER exposure_drains_no_update
BEFORE UPDATE ON exposure_drains
BEGIN
  SELECT RAISE(ABORT, 'exposure drain record is immutable');
END;

CREATE TRIGGER exposure_drains_no_delete
BEFORE DELETE ON exposure_drains
BEGIN
  SELECT RAISE(ABORT, 'exposure drain record cannot be deleted');
END;

CREATE TABLE exposure_requests (
  project_id TEXT NOT NULL,
  operation_type TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  fingerprint BLOB NOT NULL,
  resource_id TEXT NOT NULL,
  operation_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (project_id, operation_type, idempotency_key),
  FOREIGN KEY (project_id) REFERENCES projects(id),
  FOREIGN KEY (operation_id) REFERENCES operations(id)
);
