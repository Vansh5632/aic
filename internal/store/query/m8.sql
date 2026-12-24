-- name: GetInstallationState :one
SELECT id, installation_epoch, updated_at FROM installation_state WHERE id = 1;

-- name: UpdateInstallationEpoch :execrows
UPDATE installation_state SET installation_epoch = ?, updated_at = ? WHERE id = 1 AND installation_epoch < ?;

-- name: GetGatewaySession :one
SELECT id, session_epoch, gateway_instance_id, peer_pid, connected, updated_at
FROM gateway_sessions WHERE id = 1;

-- name: InsertGatewaySession :exec
INSERT INTO gateway_sessions (
  id, session_epoch, gateway_instance_id, peer_pid, connected, updated_at
) VALUES (1, ?, ?, ?, ?, ?);

-- name: ReplaceGatewaySession :execrows
UPDATE gateway_sessions
SET session_epoch = ?, gateway_instance_id = ?, peer_pid = ?, connected = 1, updated_at = ?
WHERE id = 1 AND session_epoch = ?;

-- name: DisconnectGatewaySession :execrows
UPDATE gateway_sessions SET connected = 0, updated_at = ?
WHERE id = 1 AND session_epoch = ? AND connected = 1;

-- name: InsertServiceExposure :exec
INSERT INTO service_exposures (
  id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetServiceExposure :one
SELECT id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
FROM service_exposures WHERE id = ?;

-- name: GetLiveExposureByDefinition :one
SELECT id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
FROM service_exposures
WHERE definition_id = ? AND desired_state != 'DELETE_REQUESTED' AND observed_state != 'CLOSED';

-- name: ListServiceExposuresByProject :many
SELECT id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
FROM service_exposures WHERE project_id = ? ORDER BY created_at;

-- name: ListLiveExposures :many
SELECT id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
FROM service_exposures
WHERE observed_state != 'CLOSED';

-- name: ListLiveExposuresByEnvironment :many
SELECT id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
FROM service_exposures
WHERE environment_id = ? AND observed_state != 'CLOSED';

-- name: ListLiveExposuresByNetwork :many
SELECT id, project_id, environment_id, definition_id, network_id, alias, mode, scope,
  desired_state, observed_state, generation, created_at, requested_host_port
FROM service_exposures
WHERE network_id = ? AND observed_state != 'CLOSED';

-- name: UpdateExposureDesired :execrows
UPDATE service_exposures SET desired_state = ?, generation = generation + 1
WHERE id = ? AND desired_state = ?;

-- name: UpdateExposureObserved :execrows
UPDATE service_exposures SET observed_state = ?
WHERE id = ? AND observed_state = ?;

-- name: InsertListenerReservation :exec
INSERT INTO listener_reservations (
  id, project_id, exposure_id, bind_addr, host_port, published, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetListenerReservation :one
SELECT id, project_id, exposure_id, bind_addr, host_port, published, state, created_at
FROM listener_reservations WHERE id = ?;

-- name: GetLiveListenerByExposure :one
SELECT id, project_id, exposure_id, bind_addr, host_port, published, state, created_at
FROM listener_reservations WHERE exposure_id = ? AND state != 'RELEASED';

-- name: GetLiveListenerByPort :one
SELECT id, project_id, exposure_id, bind_addr, host_port, published, state, created_at
FROM listener_reservations WHERE bind_addr = ? AND host_port = ? AND state != 'RELEASED';

-- name: ListLiveListenerReservations :many
SELECT id, project_id, exposure_id, bind_addr, host_port, published, state, created_at
FROM listener_reservations WHERE state != 'RELEASED';

-- name: ListOccupiedHostPorts :many
SELECT host_port FROM listener_reservations WHERE bind_addr = '127.0.0.1' AND state != 'RELEASED';

-- name: UpdateListenerState :execrows
UPDATE listener_reservations SET state = ? WHERE id = ? AND state = ?;

-- name: MarkListenerPublished :execrows
UPDATE listener_reservations SET published = 1 WHERE id = ? AND published = 0;

-- name: InsertExposureRoute :exec
INSERT INTO exposure_routes (
  id, project_id, exposure_id, endpoint_id, attachment_id, reservation_id,
  route_generation, exposure_generation, service_generation, binding_generation,
  network_generation, runtime_generation, installation_epoch, gateway_session_epoch,
  upstream_ipv4, upstream_port, state, active_connections, in_flight_dials, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetExposureRoute :one
SELECT id, project_id, exposure_id, endpoint_id, attachment_id, reservation_id,
  route_generation, exposure_generation, service_generation, binding_generation,
  network_generation, runtime_generation, installation_epoch, gateway_session_epoch,
  upstream_ipv4, upstream_port, state, active_connections, in_flight_dials, created_at
FROM exposure_routes WHERE id = ?;

-- name: GetLiveRouteByExposure :one
SELECT id, project_id, exposure_id, endpoint_id, attachment_id, reservation_id,
  route_generation, exposure_generation, service_generation, binding_generation,
  network_generation, runtime_generation, installation_epoch, gateway_session_epoch,
  upstream_ipv4, upstream_port, state, active_connections, in_flight_dials, created_at
FROM exposure_routes
WHERE exposure_id = ? AND state IN ('PENDING', 'INSTALLING', 'ACTIVE', 'DRAINING', 'REVOKING', 'UNKNOWN');

-- name: ListLiveExposureRoutes :many
SELECT id, project_id, exposure_id, endpoint_id, attachment_id, reservation_id,
  route_generation, exposure_generation, service_generation, binding_generation,
  network_generation, runtime_generation, installation_epoch, gateway_session_epoch,
  upstream_ipv4, upstream_port, state, active_connections, in_flight_dials, created_at
FROM exposure_routes
WHERE state IN ('PENDING', 'INSTALLING', 'ACTIVE', 'DRAINING', 'REVOKING', 'UNKNOWN');

-- name: UpdateRouteState :execrows
UPDATE exposure_routes SET state = ? WHERE id = ? AND state = ?;

-- name: UpdateRouteCounters :execrows
UPDATE exposure_routes SET active_connections = ?, in_flight_dials = ?
WHERE id = ? AND state = ?;

-- name: InsertGatewayGrant :exec
INSERT INTO gateway_destination_grants (
  id, project_id, exposure_route_id, bridge, veth_index, mac, ipv4, port, state, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetGatewayGrant :one
SELECT id, project_id, exposure_route_id, bridge, veth_index, mac, ipv4, port, state, created_at
FROM gateway_destination_grants WHERE id = ?;

-- name: GetLiveGrantByRoute :one
SELECT id, project_id, exposure_route_id, bridge, veth_index, mac, ipv4, port, state, created_at
FROM gateway_destination_grants WHERE exposure_route_id = ? AND state != 'REMOVED';

-- name: ListLiveGatewayGrants :many
SELECT id, project_id, exposure_route_id, bridge, veth_index, mac, ipv4, port, state, created_at
FROM gateway_destination_grants WHERE state IN ('PENDING', 'VERIFIED', 'REVOKING', 'UNKNOWN');

-- name: ListVerifiedGatewayGrants :many
SELECT id, project_id, exposure_route_id, bridge, veth_index, mac, ipv4, port, state, created_at
FROM gateway_destination_grants WHERE state = 'VERIFIED';

-- name: UpdateGrantState :execrows
UPDATE gateway_destination_grants SET state = ? WHERE id = ? AND state = ?;

-- name: InsertExposureDrain :exec
INSERT INTO exposure_drains (
  operation_id, environment_id, runtime_generation, mode, drain_deadline_ms, drain_deadline_at, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetExposureDrainByOperation :one
SELECT operation_id, environment_id, runtime_generation, mode, drain_deadline_ms, drain_deadline_at, created_at
FROM exposure_drains WHERE operation_id = ?;

-- name: GetLatestExposureDrain :one
SELECT operation_id, environment_id, runtime_generation, mode, drain_deadline_ms, drain_deadline_at, created_at
FROM exposure_drains WHERE environment_id = ?
ORDER BY created_at DESC
LIMIT 1;

-- name: GetExposureRequest :one
SELECT project_id, operation_type, idempotency_key, fingerprint, resource_id, operation_id, created_at
FROM exposure_requests
WHERE project_id = ? AND operation_type = ? AND idempotency_key = ?;

-- name: InsertExposureRequest :exec
INSERT INTO exposure_requests (
  project_id, operation_type, idempotency_key, fingerprint, resource_id, operation_id, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetServiceDefinition :one
SELECT id, project_id, environment_id, network_id, port, protocol, path, created_at, revision, success_status
FROM service_definitions WHERE id = ?;

-- name: GetServiceDefinitionByEnvironment :one
SELECT id, project_id, environment_id, network_id, port, protocol, path, created_at, revision, success_status
FROM service_definitions WHERE environment_id = ?;

-- name: ListServiceDefinitionsByAlias :many
SELECT d.id, d.project_id, d.environment_id, d.network_id, d.port, d.protocol, d.path, d.created_at, d.revision, d.success_status, a.normalized_alias
FROM service_definitions d
JOIN network_alias_reservations a
  ON a.environment_id = d.environment_id AND a.network_id = d.network_id AND a.state != 'RELEASED'
WHERE d.project_id = ? AND a.normalized_alias = ?;

-- name: GetServiceEndpointByDefinition :one
SELECT id, project_id, definition_id, generation, address, observation, updated_at,
  attachment_id, success_streak, failure_streak, probe_sequence
FROM service_endpoints WHERE definition_id = ?
ORDER BY generation DESC
LIMIT 1;

-- name: GetServiceEndpoint :one
SELECT id, project_id, definition_id, generation, address, observation, updated_at,
  attachment_id, success_streak, failure_streak, probe_sequence
FROM service_endpoints WHERE id = ?;

-- name: InsertServiceEndpointFull :exec
INSERT INTO service_endpoints (
  id, project_id, definition_id, generation, address, observation, updated_at, attachment_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateServiceEndpointCurrent :execrows
UPDATE service_endpoints
SET generation = ?, address = ?, observation = ?, updated_at = ?, attachment_id = ?,
    success_streak = 0, failure_streak = 0, probe_sequence = 0
WHERE id = ? AND generation = ?;

-- name: UpdateServiceEndpointObservationState :execrows
UPDATE service_endpoints SET observation = ?, updated_at = ? WHERE id = ?;

-- name: GetNetworkAttachment :one
SELECT id, project_id, environment_id, network_id, runtime_id, generation, state, created_at,
  authorization, ipv4, mac, veth_name, veth_index, policy_generation, verified_at, role
FROM network_attachments WHERE id = ?;

-- name: GetNetworkBinding :one
SELECT id, project_id, environment_id, network_id, role, state, generation, created_at
FROM network_bindings WHERE id = ?;
