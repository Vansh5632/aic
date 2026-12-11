-- M7 identity, quarantine, and request records. 007 stays as it was applied.

ALTER TABLE network_attachments ADD COLUMN authorization TEXT NOT NULL DEFAULT 'PENDING';
ALTER TABLE network_attachments ADD COLUMN ipv4 TEXT NOT NULL DEFAULT '';
ALTER TABLE network_attachments ADD COLUMN mac TEXT NOT NULL DEFAULT '';
ALTER TABLE network_attachments ADD COLUMN veth_name TEXT NOT NULL DEFAULT '';
ALTER TABLE network_attachments ADD COLUMN veth_index INTEGER NOT NULL DEFAULT 0;
ALTER TABLE network_attachments ADD COLUMN policy_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE network_attachments ADD COLUMN verified_at TEXT NOT NULL DEFAULT '';
ALTER TABLE network_attachments ADD COLUMN role TEXT NOT NULL DEFAULT 'WORKLOAD';

CREATE TRIGGER network_attachment_authorization_insert
BEFORE INSERT ON network_attachments
WHEN NEW.authorization NOT IN ('PENDING', 'AUTHORIZED', 'REVOKING', 'REVOKED', 'UNKNOWN')
   OR NEW.role NOT IN ('WORKLOAD', 'CONTROL')
BEGIN
  SELECT RAISE(ABORT, 'unlisted attachment authorization');
END;

CREATE TRIGGER network_attachment_authorization_value
BEFORE UPDATE OF authorization, role ON network_attachments
WHEN NEW.authorization NOT IN ('PENDING', 'AUTHORIZED', 'REVOKING', 'REVOKED', 'UNKNOWN')
   OR NEW.role NOT IN ('WORKLOAD', 'CONTROL')
BEGIN
  SELECT RAISE(ABORT, 'unlisted attachment authorization');
END;

CREATE TRIGGER network_attachment_authorization_transition
BEFORE UPDATE OF authorization ON network_attachments
WHEN NOT (
  (OLD.authorization = 'PENDING' AND NEW.authorization IN ('AUTHORIZED', 'UNKNOWN'))
  OR (OLD.authorization = 'AUTHORIZED' AND NEW.authorization IN ('REVOKING', 'UNKNOWN'))
  OR (OLD.authorization = 'REVOKING' AND NEW.authorization IN ('REVOKED', 'UNKNOWN'))
  OR (OLD.authorization = 'UNKNOWN' AND NEW.authorization IN ('AUTHORIZED', 'REVOKING', 'REVOKED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted authorization transition');
END;

CREATE TRIGGER network_attachments_no_delete
BEFORE DELETE ON network_attachments
BEGIN
  SELECT RAISE(ABORT, 'network attachment history cannot be deleted');
END;

CREATE UNIQUE INDEX one_active_workload_attachment
ON network_attachments(runtime_id)
WHERE role = 'WORKLOAD' AND state != 'DETACHED_VERIFIED';

CREATE UNIQUE INDEX one_active_attachment_ip
ON network_attachments(network_id, ipv4)
WHERE ipv4 != '' AND state != 'DETACHED_VERIFIED' AND authorization != 'REVOKED';

CREATE UNIQUE INDEX one_active_attachment_mac
ON network_attachments(network_id, mac)
WHERE mac != '' AND state != 'DETACHED_VERIFIED' AND authorization != 'REVOKED';

CREATE UNIQUE INDEX one_active_attachment_veth
ON network_attachments(veth_index)
WHERE veth_index > 0 AND state != 'DETACHED_VERIFIED' AND authorization != 'REVOKED';

ALTER TABLE policy_instances ADD COLUMN source_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE policy_instances ADD COLUMN observed_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE policy_instances ADD COLUMN verified_at TEXT NOT NULL DEFAULT '';

CREATE TRIGGER policy_insert_verified
BEFORE INSERT ON policy_instances
WHEN NEW.state = 'VERIFIED' AND (
  length(NEW.digest) != 64
  OR length(NEW.observed_digest) != 64
  OR lower(NEW.digest) = 'applied'
  OR lower(NEW.observed_digest) = 'applied'
)
BEGIN
  SELECT RAISE(ABORT, 'verified policy requires source and observed digests');
END;

CREATE TRIGGER policy_digest_not_literal
BEFORE INSERT ON policy_instances
WHEN lower(NEW.digest) = 'applied'
  OR lower(NEW.source_digest) = 'applied'
  OR lower(NEW.observed_digest) = 'applied'
BEGIN
  SELECT RAISE(ABORT, 'policy digest must not be the literal applied');
END;

CREATE TRIGGER policy_verified_has_digest
BEFORE UPDATE OF state, digest, observed_digest ON policy_instances
WHEN NEW.state = 'VERIFIED' AND (
  length(NEW.digest) != 64
  OR length(NEW.observed_digest) != 64
  OR lower(NEW.digest) = 'applied'
  OR lower(NEW.observed_digest) = 'applied'
)
BEGIN
  SELECT RAISE(ABORT, 'verified policy requires source and observed digests');
END;

CREATE TABLE network_requests (
  project_id TEXT NOT NULL,
  operation_type TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  fingerprint BLOB NOT NULL,
  resource_id TEXT NOT NULL,
  operation_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (project_id, operation_type, idempotency_key),
  FOREIGN KEY (resource_id, project_id) REFERENCES network_resources(id, project_id)
);

CREATE TABLE quarantine_records (
  id TEXT PRIMARY KEY,
  scope TEXT NOT NULL CHECK (scope IN ('ENDPOINT', 'NETWORK', 'MANAGED')),
  resource_id TEXT NOT NULL,
  generation INTEGER NOT NULL CHECK (generation >= 1),
  reason TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN (
    'REQUESTED', 'ENFORCING', 'ENFORCED', 'RECOVERING', 'ENFORCEMENT_FAILED', 'RELEASED'
  )),
  detected_at TEXT NOT NULL,
  verified_at TEXT NOT NULL DEFAULT '',
  resolved_at TEXT NOT NULL DEFAULT ''
);

CREATE TRIGGER quarantine_insert_requested
BEFORE INSERT ON quarantine_records
WHEN NEW.state != 'REQUESTED'
BEGIN
  SELECT RAISE(ABORT, 'quarantine starts requested');
END;

CREATE TRIGGER quarantine_transition
BEFORE UPDATE OF state ON quarantine_records
WHEN NOT (
  (OLD.state = 'REQUESTED' AND NEW.state IN ('ENFORCING', 'ENFORCEMENT_FAILED', 'RECOVERING'))
  OR (OLD.state = 'ENFORCING' AND NEW.state IN ('ENFORCED', 'ENFORCEMENT_FAILED'))
  OR (OLD.state = 'ENFORCED' AND NEW.state IN ('ENFORCING', 'ENFORCEMENT_FAILED', 'RECOVERING'))
  OR (OLD.state = 'ENFORCEMENT_FAILED' AND NEW.state IN ('ENFORCING', 'RECOVERING'))
  OR (OLD.state = 'RECOVERING' AND NEW.state IN ('ENFORCED', 'ENFORCEMENT_FAILED', 'RELEASED'))
)
BEGIN
  SELECT RAISE(ABORT, 'unlisted quarantine transition');
END;

ALTER TABLE service_definitions ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE service_definitions ADD COLUMN success_status INTEGER NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX one_service_definition_per_environment
ON service_definitions(environment_id);

ALTER TABLE service_endpoints ADD COLUMN attachment_id TEXT NOT NULL DEFAULT '';
ALTER TABLE service_endpoints ADD COLUMN success_streak INTEGER NOT NULL DEFAULT 0;
ALTER TABLE service_endpoints ADD COLUMN failure_streak INTEGER NOT NULL DEFAULT 0;
ALTER TABLE service_endpoints ADD COLUMN probe_sequence INTEGER NOT NULL DEFAULT 0;
