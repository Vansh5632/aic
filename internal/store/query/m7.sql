-- name: InsertNetworkResource :exec
INSERT INTO network_resources (
  id, project_id, name, profile, state, generation, quarantined, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetNetworkResource :one
SELECT id, project_id, name, profile, state, generation, quarantined, created_at
FROM network_resources WHERE id = ?;

-- name: UpdateNetworkState :execrows
UPDATE network_resources SET state = ? WHERE id = ? AND state = ?;

-- name: SetNetworkQuarantine :execrows
UPDATE network_resources SET quarantined = ? WHERE id = ?;

-- name: InsertNetworkBinding :exec
INSERT INTO network_bindings (
  id, project_id, environment_id, network_id, role, state, generation, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetWorkloadBinding :one
SELECT id, project_id, environment_id, network_id, role, state, generation, created_at
FROM network_bindings
WHERE environment_id = ? AND state != 'REMOVED';

-- name: ListNetworkBindings :many
SELECT id, project_id, environment_id, network_id, role, state, generation, created_at
FROM network_bindings
WHERE network_id = ? AND state != 'REMOVED'
ORDER BY created_at, id;

-- name: InsertNetworkInstance :exec
INSERT INTO network_instances (
  id, project_id, network_id, generation, docker_id, subnet, bridge_name, state, operation_id, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListNetworkInstances :many
SELECT id, project_id, network_id, generation, docker_id, subnet, bridge_name, state, operation_id, created_at
FROM network_instances;

-- name: GetNetworkInstance :one
SELECT id, project_id, network_id, generation, docker_id, subnet, bridge_name, state, operation_id, created_at
FROM network_instances WHERE network_id = ? AND generation = ?;

-- name: InsertSubnetAllocation :exec
INSERT INTO subnet_allocations (
  id, project_id, network_id, start_addr, end_addr, prefix, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListOccupiedSubnets :many
SELECT id, project_id, network_id, start_addr, end_addr, prefix, state, created_at
FROM subnet_allocations WHERE state != 'RELEASED';

-- name: UpdateSubnetState :execrows
UPDATE subnet_allocations SET state = ? WHERE network_id = ? AND state = ?;

-- name: InsertNetworkAttachment :exec
INSERT INTO network_attachments (
  id, project_id, environment_id, network_id, runtime_id, generation, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetAttachmentByEnvironment :one
SELECT id, project_id, environment_id, network_id, runtime_id, generation, state, created_at,
  authorization, ipv4, mac, veth_name, veth_index, policy_generation, verified_at, role
FROM network_attachments
WHERE environment_id = ? AND generation = ?
ORDER BY created_at DESC, rowid DESC
LIMIT 1;

-- name: UpdateAttachmentIdentity :execrows
UPDATE network_attachments
SET ipv4 = ?, mac = ?, veth_name = ?, veth_index = ?
WHERE id = ? AND state = ?;

-- name: UpdateAttachmentAuthorization :execrows
UPDATE network_attachments
SET authorization = ?, policy_generation = ?, verified_at = ?
WHERE id = ? AND authorization = ?;

-- name: UpdateAttachmentState :execrows
UPDATE network_attachments SET state = ? WHERE id = ? AND state = ?;

-- name: ReleaseEnvironmentAlias :exec
UPDATE network_alias_reservations SET state = 'RELEASED'
WHERE environment_id = ? AND network_id = ? AND state != 'RELEASED';

-- name: InsertAliasReservation :exec
INSERT INTO network_alias_reservations (
  id, project_id, network_id, environment_id, normalized_alias, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetReservedAliasByEnvironment :one
SELECT normalized_alias FROM network_alias_reservations
WHERE environment_id = ? AND state = 'RESERVED';

-- name: InsertServiceDefinition :exec
INSERT INTO service_definitions (
  id, project_id, environment_id, network_id, port, protocol, path, created_at, revision, success_status
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListServiceDefinitionsByEnvironment :many
SELECT id, project_id, environment_id, network_id, port, protocol, path, created_at
FROM service_definitions WHERE environment_id = ?;

-- name: InsertServiceEndpoint :exec
INSERT INTO service_endpoints (
  id, project_id, definition_id, generation, address, observation, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdateServiceObservation :execrows
UPDATE service_endpoints
SET observation = ?, updated_at = ?, success_streak = ?, failure_streak = ?, probe_sequence = ?
WHERE id = ? AND generation = ? AND probe_sequence = ? AND observation != 'STOPPED';

-- name: ListProbeTargets :many
SELECT e.id, e.generation, e.address, e.observation, e.success_streak, e.failure_streak,
  e.probe_sequence, e.attachment_id, e.updated_at, d.port, d.protocol, d.path, d.revision, d.success_status
FROM service_endpoints e
JOIN service_definitions d ON d.id = e.definition_id
WHERE e.observation NOT IN ('STOPPED', 'UNBOUND');

-- name: ListProbePolicyTargets :many
SELECT a.id, a.ipv4, d.port, a.mac, a.veth_index
FROM network_attachments a
JOIN service_definitions d
  ON d.environment_id = a.environment_id AND d.network_id = a.network_id
WHERE a.authorization = 'AUTHORIZED'
  AND a.state = 'ATTACHED'
  AND a.ipv4 != ''
  AND a.veth_index > 0;

-- name: GetLiveAttachmentByEnvironment :one
SELECT id, project_id, environment_id, network_id, runtime_id, generation, state, created_at,
  authorization, ipv4, mac, veth_name, veth_index, policy_generation, verified_at, role
FROM network_attachments
WHERE environment_id = ? AND state = 'ATTACHED'
ORDER BY generation DESC, created_at DESC, rowid DESC
LIMIT 1;

-- name: GetNetworkRequest :one
SELECT project_id, operation_type, idempotency_key, fingerprint, resource_id, operation_id, created_at
FROM network_requests
WHERE project_id = ? AND operation_type = ? AND idempotency_key = ?;

-- name: InsertNetworkRequest :exec
INSERT INTO network_requests (
  project_id, operation_type, idempotency_key, fingerprint, resource_id, operation_id, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: InsertQuarantineRecord :exec
INSERT INTO quarantine_records (
  id, scope, resource_id, generation, reason, state, detected_at, verified_at, resolved_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateQuarantineState :execrows
UPDATE quarantine_records
SET state = ?, verified_at = ?, resolved_at = ?
WHERE id = ? AND state = ?;

-- name: GetActiveQuarantine :one
SELECT id, scope, resource_id, generation, reason, state, detected_at, verified_at, resolved_at
FROM quarantine_records
WHERE resource_id = ? AND reason = ? AND state != 'RELEASED'
LIMIT 1;

-- name: CountOpenQuarantine :one
SELECT COUNT(*) FROM quarantine_records WHERE resource_id = ? AND state != 'RELEASED';

-- name: CountLiveAttachments :one
SELECT COUNT(*) FROM network_attachments
WHERE environment_id = ? AND network_id = ? AND state != 'DETACHED_VERIFIED';

-- name: CountActiveNetworkBindings :one
SELECT COUNT(*) FROM network_bindings WHERE network_id = ? AND state != 'REMOVED';

-- name: UpdateNetworkBindingState :execrows
UPDATE network_bindings SET state = ? WHERE id = ? AND state = ?;

-- name: UpdatePolicyVerification :execrows
UPDATE policy_instances
SET state = ?, digest = ?, source_digest = ?, observed_digest = ?, verified_at = ?
WHERE id = ? AND state = ?;

-- name: ListServiceEndpoints :many
SELECT id, project_id, definition_id, generation, address, observation, updated_at
FROM service_endpoints;

-- name: InsertPolicyInstance :exec
INSERT INTO policy_instances (
  id, project_id, network_id, generation, digest, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetPolicyInstance :one
SELECT id, project_id, network_id, generation, digest, state, created_at, source_digest, observed_digest, verified_at
FROM policy_instances WHERE network_id = ? AND generation = ?;

-- name: ListNetworkEndpoints :many
SELECT id, project_id, environment_id, network_id, runtime_id, generation, state, created_at,
  authorization, ipv4, mac, veth_name, veth_index, policy_generation, verified_at, role
FROM network_attachments
WHERE network_id = ? AND state = 'ATTACHED' AND veth_index > 0 AND ipv4 != '' AND mac != '';

-- name: ListUnauthorizedAttachments :many
SELECT id, project_id, environment_id, network_id, runtime_id, generation, state, created_at,
  authorization, ipv4, mac, veth_name, veth_index, policy_generation, verified_at, role
FROM network_attachments
WHERE authorization = 'PENDING' AND state = 'ATTACHED' AND veth_index > 0;

-- name: UpdatePolicyState :execrows
UPDATE policy_instances SET state = ? WHERE network_id = ? AND generation = ? AND state = ?;
