package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	gatewayv1 "github.com/vansh5632/aic/gen/go/gateway/v1"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

var (
	// ErrRejected is an exposure refusal.
	ErrRejected = errors.New("rejected")
	// ErrNotFound is a missing exposure.
	ErrNotFound = errors.New("not found")
	// ErrConflict is the same idempotency key with a different request.
	ErrConflict = errors.New("conflict")
)

const (
	opExpose  = "EXPOSE"
	opDisable = "DISABLE_EXPOSURE"
	opDelete  = "DELETE_EXPOSURE"
)

// Policy reapplies the operational firewall after a grant change.
type Policy interface {
	ReapplyPolicy(ctx context.Context) error
}

// Commander sends one gateway command and waits for the acknowledgement.
type Commander interface {
	Connected() bool
	SessionEpoch() uint64
	InstallationEpoch() uint64
	PeerPID() int32
	Bind(ctx context.Context, req *gatewayv1.BindListener) (*gatewayv1.Ack, error)
	Close(ctx context.Context, req *gatewayv1.CloseListener) (*gatewayv1.Ack, error)
	Install(ctx context.Context, req *gatewayv1.InstallRoute) (*gatewayv1.Ack, error)
	Drain(ctx context.Context, req *gatewayv1.DrainRoute) (*gatewayv1.Ack, error)
	Revoke(ctx context.Context, req *gatewayv1.RevokeRoute) (*gatewayv1.Ack, error)
}

// Inspector reads kernel sockets and fences an uncertain gateway.
type Inspector interface {
	ListenerBound(port int, uid uint32) (bool, error)
	PortOccupied(port int) (bool, error)
	ConnectionsRemain(port int, uid uint32) (bool, error)
	Fence(pid int) error
}

// Service commits exposure intent, then performs the gateway and firewall effects.
type Service struct {
	DB      *store.DB
	Config  Config
	Policy  Policy
	Gateway Commander
	Inspect Inspector
	Now     func() time.Time
	NewID   func() string
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Service) id() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return fmt.Sprintf("%d", s.now().UnixNano())
}

// Expose creates or re-enables one local exposure for an existing service.
func (s *Service) Expose(ctx context.Context, req *apiv1.ExposeRequest) (*apiv1.ServiceExposure, error) {
	if err := s.Config.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrRejected, err)
	}
	if req.GetIdempotencyKey() == "" || req.GetProjectId() == "" || req.GetAlias() == "" || req.GetContainerPort() <= 0 {
		return nil, fmt.Errorf("idempotency key, project, alias, and container port are required: %w", ErrRejected)
	}
	alias, err := network.Normalize(req.GetAlias())
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrRejected, err)
	}
	fp := fingerprint(req.GetProjectId(), alias, fmt.Sprintf("%d", req.GetContainerPort()), req.GetNetworkId(), fmt.Sprintf("%d", req.GetHostPort()))
	var exposure sqlcgen.ServiceExposure
	err = s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		stored, err := q.GetExposureRequest(ctx, sqlcgen.GetExposureRequestParams{
			ProjectID: req.GetProjectId(), OperationType: opExpose, IdempotencyKey: req.GetIdempotencyKey(),
		})
		if err == nil {
			if !bytes.Equal(stored.Fingerprint, fp) {
				return ErrConflict
			}
			exposure, err = q.GetServiceExposure(ctx, stored.ResourceID)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		def, err := lookupService(ctx, q, req.GetProjectId(), alias, req.GetNetworkId(), req.GetContainerPort())
		if err != nil {
			return err
		}
		live, err := q.GetLiveExposureByDefinition(ctx, def.ID)
		if err == nil {
			if live.DesiredState == string(DesiredDisabled) {
				if _, err := q.UpdateExposureDesired(ctx, sqlcgen.UpdateExposureDesiredParams{
					DesiredState: string(DesiredEnabled), ID: live.ID, DesiredState_2: live.DesiredState,
				}); err != nil {
					return err
				}
				live.DesiredState = string(DesiredEnabled)
			}
			exposure = live
			return insertRequest(ctx, q, s, req.GetProjectId(), opExpose, req.GetIdempotencyKey(), fp, live.ID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		occupied, err := q.ListOccupiedHostPorts(ctx)
		if err != nil {
			return err
		}
		port, err := ChoosePort(s.Config, int(req.GetHostPort()), occupiedSet(occupied))
		if err != nil {
			return fmt.Errorf("%w: %s", ErrRejected, err)
		}
		stamp := s.now().UTC().Format(time.RFC3339Nano)
		id := s.id()
		if err := q.InsertServiceExposure(ctx, sqlcgen.InsertServiceExposureParams{
			ID: id, ProjectID: def.ProjectID, EnvironmentID: def.EnvironmentID, DefinitionID: def.ID,
			NetworkID: def.NetworkID, Alias: alias, Mode: "TCP_FORWARD", Scope: "LOCAL_ONLY",
			DesiredState: string(DesiredEnabled), ObservedState: string(ObservedProvisioning), Generation: 1, CreatedAt: stamp,
		}); err != nil {
			return err
		}
		if err := q.InsertListenerReservation(ctx, sqlcgen.InsertListenerReservationParams{
			ID: s.id(), ProjectID: def.ProjectID, ExposureID: id, BindAddr: "127.0.0.1",
			HostPort: int64(port), Published: 0, State: string(ListenerReserved), CreatedAt: stamp,
		}); err != nil {
			return err
		}
		exposure, err = q.GetServiceExposure(ctx, id)
		if err != nil {
			return err
		}
		return insertRequest(ctx, q, s, req.GetProjectId(), opExpose, req.GetIdempotencyKey(), fp, id)
	})
	if err != nil {
		return nil, err
	}
	if err := s.realize(ctx, exposure.ID); err != nil {
		return nil, err
	}
	return s.view(ctx, exposure.ID)
}

func lookupService(ctx context.Context, q *sqlcgen.Queries, projectID, alias, networkID string, port int64) (sqlcgen.ServiceDefinition, error) {
	rows, err := q.ListServiceDefinitionsByAlias(ctx, sqlcgen.ListServiceDefinitionsByAliasParams{
		ProjectID: projectID, NormalizedAlias: alias,
	})
	if err != nil {
		return sqlcgen.ServiceDefinition{}, err
	}
	var matched []sqlcgen.ListServiceDefinitionsByAliasRow
	for _, row := range rows {
		if networkID != "" && row.NetworkID != networkID {
			continue
		}
		matched = append(matched, row)
	}
	if len(matched) == 0 {
		return sqlcgen.ServiceDefinition{}, fmt.Errorf("service %s is not declared: %w", alias, ErrRejected)
	}
	if len(matched) > 1 {
		return sqlcgen.ServiceDefinition{}, fmt.Errorf("alias %s matches more than one network: %w", alias, ErrRejected)
	}
	if matched[0].Port != port {
		return sqlcgen.ServiceDefinition{}, fmt.Errorf("container port %d does not match the declared service: %w", port, ErrRejected)
	}
	return sqlcgen.ServiceDefinition{
		ID: matched[0].ID, ProjectID: matched[0].ProjectID, EnvironmentID: matched[0].EnvironmentID,
		NetworkID: matched[0].NetworkID, Port: matched[0].Port, Protocol: matched[0].Protocol,
		Path: matched[0].Path, CreatedAt: matched[0].CreatedAt, Revision: matched[0].Revision, SuccessStatus: matched[0].SuccessStatus,
	}, nil
}

func insertRequest(ctx context.Context, q *sqlcgen.Queries, s *Service, projectID, opType, key string, fp []byte, resourceID string) error {
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	opID := s.id()
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: opID, ScopeType: "PROJECT", ScopeID: projectID, IdempotencyKey: key,
		Fingerprint: fp, Payload: fp, State: "PENDING", OperationType: opType, TargetID: resourceID, Revision: 1, CreatedAt: stamp,
	}); err != nil {
		return err
	}
	return q.InsertExposureRequest(ctx, sqlcgen.InsertExposureRequestParams{
		ProjectID: projectID, OperationType: opType, IdempotencyKey: key, Fingerprint: fp,
		ResourceID: resourceID, OperationID: opID, CreatedAt: stamp,
	})
}

func (s *Service) realize(ctx context.Context, exposureID string) error {
	q := s.DB.Queries()
	exposure, err := q.GetServiceExposure(ctx, exposureID)
	if err != nil {
		return err
	}
	if exposure.DesiredState != string(DesiredEnabled) {
		return nil
	}
	listener, err := q.GetLiveListenerByExposure(ctx, exposureID)
	if err != nil {
		return err
	}
	if listener.State == string(ListenerBound) && listener.Published == 1 && s.Inspect != nil {
		occupied, err := s.Inspect.PortOccupied(int(listener.HostPort))
		if err != nil {
			return err
		}
		bound, err := s.Inspect.ListenerBound(int(listener.HostPort), s.Config.UID)
		if err != nil {
			return err
		}
		if occupied && !bound {
			_ = s.moveListener(ctx, listener, ListenerPortConflict)
			return s.setObserved(ctx, exposure, ObservedPortConflict)
		}
		if !bound {
			if err := s.moveListener(ctx, listener, ListenerUnknown); err != nil {
				return err
			}
			listener.State = string(ListenerUnknown)
		}
	}
	if listener.State == string(ListenerReserved) || listener.State == string(ListenerUnknown) || listener.State == string(ListenerPortConflict) {
		if err := s.bind(ctx, exposure, listener); err != nil {
			return err
		}
		listener, err = q.GetLiveListenerByExposure(ctx, exposureID)
		if err != nil {
			return err
		}
	}
	if listener.State != string(ListenerBound) {
		return nil
	}
	return s.activate(ctx, exposure, listener)
}

func (s *Service) bind(ctx context.Context, exposure sqlcgen.ServiceExposure, listener sqlcgen.ListenerReservation) error {
	if s.Gateway == nil || !s.Gateway.Connected() {
		return s.setObserved(ctx, exposure, ObservedUnavailable)
	}
	if listener.Published == 1 && s.Inspect != nil {
		occupied, err := s.Inspect.PortOccupied(int(listener.HostPort))
		if err != nil {
			return err
		}
		bound, err := s.Inspect.ListenerBound(int(listener.HostPort), s.Config.UID)
		if err != nil {
			return err
		}
		if occupied && !bound {
			_ = s.moveListener(ctx, listener, ListenerPortConflict)
			return s.setObserved(ctx, exposure, ObservedPortConflict)
		}
	}
	if err := s.moveListener(ctx, listener, ListenerBinding); err != nil {
		return err
	}
	ack, err := s.Gateway.Bind(ctx, &gatewayv1.BindListener{
		RequestId: s.id(), OperationId: listener.ID, InstallationEpoch: s.Gateway.InstallationEpoch(),
		GatewaySessionEpoch: s.Gateway.SessionEpoch(), ReservationId: listener.ID, ExposureId: exposure.ID,
		BindAddr: "127.0.0.1", HostPort: listener.HostPort,
	})
	if err != nil {
		_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerBinding)}, ListenerUnknown)
		return err
	}
	if ack.GetStatus() == gatewayv1.AckStatus_ACK_STATUS_PORT_CONFLICT {
		if listener.Published == 1 {
			_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerBinding)}, ListenerPortConflict)
			return s.setObserved(ctx, exposure, ObservedPortConflict)
		}
		_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerBinding)}, ListenerReleasing)
		_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerReleasing)}, ListenerReleased)
		return s.reallocate(ctx, exposure)
	}
	if ack.GetStatus() != gatewayv1.AckStatus_ACK_STATUS_OK {
		_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerBinding)}, ListenerUnknown)
		return fmt.Errorf("gateway bind failed: %s", ack.GetDetail())
	}
	if s.Inspect != nil {
		bound, err := s.Inspect.ListenerBound(int(listener.HostPort), s.Config.UID)
		if err != nil || !bound {
			_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerBinding)}, ListenerUnknown)
			if err != nil {
				return err
			}
			return fmt.Errorf("listener %d was not observed", listener.HostPort)
		}
	}
	if err := s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerBinding)}, ListenerBound); err != nil {
		return err
	}
	_, _ = s.DB.Queries().MarkListenerPublished(ctx, listener.ID)
	return s.setObserved(ctx, exposure, ObservedListening)
}

func (s *Service) reallocate(ctx context.Context, exposure sqlcgen.ServiceExposure) error {
	occupied, err := s.DB.Queries().ListOccupiedHostPorts(ctx)
	if err != nil {
		return err
	}
	port, err := ChoosePort(s.Config, 0, occupiedSet(occupied))
	if err != nil {
		return err
	}
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	if err := s.DB.Queries().InsertListenerReservation(ctx, sqlcgen.InsertListenerReservationParams{
		ID: s.id(), ProjectID: exposure.ProjectID, ExposureID: exposure.ID, BindAddr: "127.0.0.1",
		HostPort: int64(port), Published: 0, State: string(ListenerReserved), CreatedAt: stamp,
	}); err != nil {
		return err
	}
	listener, err := s.DB.Queries().GetLiveListenerByExposure(ctx, exposure.ID)
	if err != nil {
		return err
	}
	return s.bind(ctx, exposure, listener)
}

func (s *Service) activate(ctx context.Context, exposure sqlcgen.ServiceExposure, listener sqlcgen.ListenerReservation) error {
	q := s.DB.Queries()
	if live, err := q.GetLiveRouteByExposure(ctx, exposure.ID); err == nil {
		if s.Gateway != nil && live.GatewaySessionEpoch == int64(s.Gateway.SessionEpoch()) && live.InstallationEpoch == int64(s.Gateway.InstallationEpoch()) && live.State == string(RouteActive) {
			return nil
		}
		if _, err := s.retireExposure(ctx, exposure, "EMERGENCY", s.now()); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	def, err := q.GetServiceDefinition(ctx, exposure.DefinitionID)
	if err != nil {
		return err
	}
	endpoint, err := q.GetServiceEndpointByDefinition(ctx, def.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return s.setObserved(ctx, exposure, ObservedUnavailable)
		}
		return err
	}
	if endpoint.AttachmentID == "" || endpoint.Observation == "STOPPED" || endpoint.Observation == "UNBOUND" {
		return s.setObserved(ctx, exposure, ObservedUnavailable)
	}
	attachment, err := q.GetNetworkAttachment(ctx, endpoint.AttachmentID)
	if err != nil {
		return err
	}
	if attachment.State != "ATTACHED" || attachment.Authorization != "AUTHORIZED" || attachment.Ipv4 == "" || attachment.VethIndex <= 0 {
		return s.setObserved(ctx, exposure, ObservedUnavailable)
	}
	netRes, err := q.GetNetworkResource(ctx, exposure.NetworkID)
	if err != nil {
		return err
	}
	inst, err := q.GetNetworkInstance(ctx, sqlcgen.GetNetworkInstanceParams{NetworkID: netRes.ID, Generation: netRes.Generation})
	if err != nil {
		return err
	}
	binding, err := q.GetWorkloadBinding(ctx, exposure.EnvironmentID)
	if err != nil {
		return err
	}
	if s.Gateway == nil || !s.Gateway.Connected() {
		return s.setObserved(ctx, exposure, ObservedUnavailable)
	}
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	routeID := s.id()
	grantID := s.id()
	if err := q.InsertExposureRoute(ctx, sqlcgen.InsertExposureRouteParams{
		ID: routeID, ProjectID: exposure.ProjectID, ExposureID: exposure.ID, EndpointID: endpoint.ID,
		AttachmentID: attachment.ID, ReservationID: listener.ID, RouteGeneration: 1,
		ExposureGeneration: exposure.Generation, ServiceGeneration: endpoint.Generation,
		BindingGeneration: binding.Generation, NetworkGeneration: netRes.Generation, RuntimeGeneration: attachment.Generation,
		InstallationEpoch: int64(s.Gateway.InstallationEpoch()), GatewaySessionEpoch: int64(s.Gateway.SessionEpoch()),
		UpstreamIpv4: attachment.Ipv4, UpstreamPort: def.Port, State: string(RoutePending), CreatedAt: stamp,
	}); err != nil {
		return err
	}
	if err := q.InsertGatewayGrant(ctx, sqlcgen.InsertGatewayGrantParams{
		ID: grantID, ProjectID: exposure.ProjectID, ExposureRouteID: routeID, Bridge: inst.BridgeName,
		VethIndex: attachment.VethIndex, Mac: attachment.Mac, Ipv4: attachment.Ipv4, Port: def.Port,
		State: string(GrantPending), CreatedAt: stamp,
	}); err != nil {
		return err
	}
	if s.Policy != nil {
		if err := s.Policy.ReapplyPolicy(ctx); err != nil {
			_ = s.moveGrant(ctx, grantID, GrantPending, GrantUnknown)
			_ = s.moveRoute(ctx, routeID, RoutePending, RouteUnknown)
			return err
		}
	}
	if err := s.moveGrant(ctx, grantID, GrantPending, GrantVerified); err != nil {
		return err
	}
	if err := s.moveRoute(ctx, routeID, RoutePending, RouteInstalling); err != nil {
		return err
	}
	ack, err := s.Gateway.Install(ctx, &gatewayv1.InstallRoute{
		RequestId: s.id(), OperationId: routeID, InstallationEpoch: s.Gateway.InstallationEpoch(),
		GatewaySessionEpoch: s.Gateway.SessionEpoch(), RouteId: routeID, ExposureId: exposure.ID,
		ReservationId: listener.ID, HostPort: listener.HostPort, UpstreamIpv4: attachment.Ipv4, UpstreamPort: def.Port,
		RouteGeneration: 1, ExposureGeneration: exposure.Generation, ServiceGeneration: endpoint.Generation,
		BindingGeneration: binding.Generation, NetworkGeneration: netRes.Generation, RuntimeGeneration: attachment.Generation,
		LeaseMs: s.Config.GrantLease.Milliseconds(),
	})
	if err != nil || ack.GetStatus() != gatewayv1.AckStatus_ACK_STATUS_OK {
		_ = s.moveRoute(ctx, routeID, RouteInstalling, RouteUnknown)
		if err != nil {
			return err
		}
		return fmt.Errorf("gateway route install failed: %s", ack.GetDetail())
	}
	if err := s.moveRoute(ctx, routeID, RouteInstalling, RouteActive); err != nil {
		return err
	}
	return s.setObserved(ctx, exposure, ObservedActive)
}

// Get returns one exposure.
func (s *Service) Get(ctx context.Context, id string) (*apiv1.ServiceExposure, error) {
	return s.view(ctx, id)
}

// List returns the project's exposures.
func (s *Service) List(ctx context.Context, projectID string) ([]*apiv1.ServiceExposure, error) {
	rows, err := s.DB.Queries().ListServiceExposuresByProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]*apiv1.ServiceExposure, 0, len(rows))
	for _, row := range rows {
		view, err := s.view(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

// Disable stops new forwards and keeps the published port.
func (s *Service) Disable(ctx context.Context, id, key string) (*apiv1.ServiceExposure, error) {
	return s.retire(ctx, id, key, opDisable, DesiredDisabled, "PLANNED")
}

// Delete retires the exposure and releases the port after fencing.
func (s *Service) Delete(ctx context.Context, id, key string) (*apiv1.ServiceExposure, error) {
	return s.retire(ctx, id, key, opDelete, DesiredDeleteRequested, "PLANNED")
}

func (s *Service) retire(ctx context.Context, id, key, opType string, desired ExposureDesired, mode string) (*apiv1.ServiceExposure, error) {
	if id == "" || key == "" {
		return nil, fmt.Errorf("exposure id and idempotency key are required: %w", ErrRejected)
	}
	fp := fingerprint(id, string(desired))
	var exposure sqlcgen.ServiceExposure
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		stored, err := q.GetExposureRequest(ctx, sqlcgen.GetExposureRequestParams{
			ProjectID: "", OperationType: opType, IdempotencyKey: key,
		})
		_ = stored
		row, err := q.GetServiceExposure(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		existing, err := q.GetExposureRequest(ctx, sqlcgen.GetExposureRequestParams{
			ProjectID: row.ProjectID, OperationType: opType, IdempotencyKey: key,
		})
		if err == nil {
			if !bytes.Equal(existing.Fingerprint, fp) {
				return ErrConflict
			}
			exposure = row
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if row.DesiredState != string(desired) {
			if !ApplyDesired(ExposureDesired(row.DesiredState), desired) {
				return fmt.Errorf("exposure %s cannot move to %s: %w", row.DesiredState, desired, ErrRejected)
			}
			if _, err := q.UpdateExposureDesired(ctx, sqlcgen.UpdateExposureDesiredParams{
				DesiredState: string(desired), ID: row.ID, DesiredState_2: row.DesiredState,
			}); err != nil {
				return err
			}
		}
		exposure, err = q.GetServiceExposure(ctx, id)
		if err != nil {
			return err
		}
		return insertRequest(ctx, q, s, row.ProjectID, opType, key, fp, id)
	})
	if err != nil {
		return nil, err
	}
	deadline := s.now().Add(s.Config.DrainDeadline)
	if _, err := s.retireExposure(ctx, exposure, mode, deadline); err != nil {
		return nil, err
	}
	return s.view(ctx, id)
}

// RetireEnvironment is ADR-0002 step 1. It returns true only after gateway
// references are gone or the gateway has been fenced.
func (s *Service) RetireEnvironment(ctx context.Context, envID string, runtimeGen int64, mode string, deadline time.Time) (bool, error) {
	rows, err := s.DB.Queries().ListLiveExposuresByEnvironment(ctx, envID)
	if err != nil {
		return false, err
	}
	if err := RetireEndpoint(ctx, s.DB, envID, s.now()); err != nil {
		return false, err
	}
	if len(rows) == 0 {
		return true, nil
	}
	done := true
	for _, row := range rows {
		finished, err := s.retireExposure(ctx, row, mode, deadline)
		if err != nil {
			return false, err
		}
		if !finished {
			done = false
		}
	}
	return done, nil
}

// RetireNetwork revokes exposures on one network.
func (s *Service) RetireNetwork(ctx context.Context, networkID, mode string, deadline time.Time) error {
	rows, err := s.DB.Queries().ListLiveExposuresByNetwork(ctx, networkID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := s.retireExposure(ctx, row, mode, deadline); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) retireExposure(ctx context.Context, exposure sqlcgen.ServiceExposure, mode string, deadline time.Time) (bool, error) {
	q := s.DB.Queries()
	route, err := q.GetLiveRouteByExposure(ctx, exposure.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if mode != "EMERGENCY" && s.Gateway != nil && s.Gateway.Connected() && (route.State == string(RouteActive) || route.State == string(RouteInstalling)) {
			if route.State == string(RouteActive) {
				_ = s.moveRoute(ctx, route.ID, RouteActive, RouteDraining)
			}
			remain := deadline.Sub(s.now())
			if remain < 0 {
				remain = 0
			}
			_, _ = s.Gateway.Drain(ctx, &gatewayv1.DrainRoute{
				RequestId: s.id(), OperationId: route.ID, InstallationEpoch: s.Gateway.InstallationEpoch(),
				GatewaySessionEpoch: s.Gateway.SessionEpoch(), RouteId: route.ID, DrainDeadlineMs: remain.Milliseconds(),
			})
			if s.now().Before(deadline) && route.ActiveConnections+route.InFlightDials > 0 {
				return false, nil
			}
		}
		if s.Gateway != nil && s.Gateway.Connected() {
			ack, revokeErr := s.Gateway.Revoke(ctx, &gatewayv1.RevokeRoute{
				RequestId: s.id(), OperationId: route.ID, InstallationEpoch: s.Gateway.InstallationEpoch(),
				GatewaySessionEpoch: s.Gateway.SessionEpoch(), RouteId: route.ID,
			})
			if revokeErr != nil || ack.GetStatus() != gatewayv1.AckStatus_ACK_STATUS_OK || ack.GetActiveConnections()+ack.GetInFlightDials() > 0 {
				if fenceErr := s.fence(ctx); fenceErr != nil {
					_ = s.moveRoute(ctx, route.ID, RouteState(route.State), RouteUnknown)
					return false, fenceErr
				}
			}
		} else if err := s.fence(ctx); err != nil {
			return false, err
		}
		if route.State != string(RouteRevoking) && route.State != string(RouteRevoked) {
			from := RouteState(route.State)
			if from == RouteActive {
				_ = s.moveRoute(ctx, route.ID, RouteActive, RouteRevoking)
			} else if from == RouteDraining {
				_ = s.moveRoute(ctx, route.ID, RouteDraining, RouteRevoking)
			} else if from == RoutePending || from == RouteInstalling || from == RouteUnknown {
				_ = s.moveRoute(ctx, route.ID, from, RouteRevoking)
			}
		}
		_ = s.moveRoute(ctx, route.ID, RouteRevoking, RouteRevoked)
		grant, gerr := q.GetLiveGrantByRoute(ctx, route.ID)
		if gerr == nil {
			if grant.State == string(GrantPending) || grant.State == string(GrantVerified) || grant.State == string(GrantUnknown) {
				_ = s.moveGrant(ctx, grant.ID, GrantState(grant.State), GrantRevoking)
			}
			if s.Policy != nil {
				if err := s.Policy.ReapplyPolicy(ctx); err != nil {
					return false, err
				}
			}
			_ = s.moveGrant(ctx, grant.ID, GrantRevoking, GrantRemoved)
		}
	}
	if exposure.DesiredState == string(DesiredDeleteRequested) {
		listener, lerr := q.GetLiveListenerByExposure(ctx, exposure.ID)
		if lerr == nil {
			if s.Gateway != nil && s.Gateway.Connected() {
				_, _ = s.Gateway.Close(ctx, &gatewayv1.CloseListener{
					RequestId: s.id(), OperationId: listener.ID, InstallationEpoch: s.Gateway.InstallationEpoch(),
					GatewaySessionEpoch: s.Gateway.SessionEpoch(), ReservationId: listener.ID, HostPort: listener.HostPort,
				})
			}
			if listener.State != string(ListenerReleasing) {
				_ = s.moveListener(ctx, listener, ListenerReleasing)
			}
			_ = s.moveListener(ctx, sqlcgen.ListenerReservation{ID: listener.ID, State: string(ListenerReleasing)}, ListenerReleased)
		}
		if exposure.ObservedState != string(ObservedClosing) && exposure.ObservedState != string(ObservedClosed) {
			_ = s.setObserved(ctx, exposure, ObservedClosing)
			exposure.ObservedState = string(ObservedClosing)
		}
		_ = s.setObserved(ctx, exposure, ObservedClosed)
	} else if exposure.DesiredState == string(DesiredDisabled) || exposure.DesiredState == string(DesiredEnabled) {
		_ = s.setObserved(ctx, exposure, ObservedUnavailable)
	}
	return true, nil
}

func (s *Service) fence(ctx context.Context) error {
	if s.Inspect == nil || s.Gateway == nil {
		return fmt.Errorf("gateway revocation is uncertain")
	}
	pid := int(s.Gateway.PeerPID())
	if err := s.Inspect.Fence(pid); err != nil {
		return err
	}
	return nil
}

// Reconcile revalidates listeners and routes. It does not trust saved state.
func (s *Service) Reconcile(ctx context.Context) error {
	rows, err := s.DB.Queries().ListLiveExposures(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.DesiredState == string(DesiredEnabled) {
			if err := s.realize(ctx, row.ID); err != nil {
				return err
			}
			continue
		}
		if _, err := s.retireExposure(ctx, row, "PLANNED", s.now().Add(s.Config.DrainDeadline)); err != nil {
			return err
		}
	}
	return nil
}

// MaterializeEndpoint writes the current service endpoint from a verified attachment.
func MaterializeEndpoint(ctx context.Context, db *store.DB, newID func() string, attachment sqlcgen.NetworkAttachment, now time.Time) error {
	def, err := db.Queries().GetServiceDefinitionByEnvironment(ctx, attachment.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if def.NetworkID != attachment.NetworkID {
		return nil
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	current, err := db.Queries().GetServiceEndpointByDefinition(ctx, def.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.Queries().InsertServiceEndpointFull(ctx, sqlcgen.InsertServiceEndpointFullParams{
			ID: newID(), ProjectID: def.ProjectID, DefinitionID: def.ID, Generation: attachment.Generation,
			Address: attachment.Ipv4, Observation: "UNKNOWN", UpdatedAt: stamp, AttachmentID: attachment.ID,
		})
	}
	if err != nil {
		return err
	}
	if current.Generation >= attachment.Generation && current.AttachmentID == attachment.ID && current.Address == attachment.Ipv4 {
		return nil
	}
	_, err = db.Queries().UpdateServiceEndpointCurrent(ctx, sqlcgen.UpdateServiceEndpointCurrentParams{
		Generation: attachment.Generation, Address: attachment.Ipv4, Observation: "UNKNOWN", UpdatedAt: stamp,
		AttachmentID: attachment.ID, ID: current.ID, Generation_2: current.Generation,
	})
	return err
}

// RetireEndpoint marks the current endpoint stopped.
func RetireEndpoint(ctx context.Context, db *store.DB, environmentID string, now time.Time) error {
	def, err := db.Queries().GetServiceDefinitionByEnvironment(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	endpoint, err := db.Queries().GetServiceEndpointByDefinition(ctx, def.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = db.Queries().UpdateServiceEndpointObservationState(ctx, sqlcgen.UpdateServiceEndpointObservationStateParams{
		Observation: "STOPPED", UpdatedAt: now.UTC().Format(time.RFC3339Nano), ID: endpoint.ID,
	})
	return err
}

// RecordDrain stores the immutable ADR-0002 step 1 drain intent.
func RecordDrain(ctx context.Context, q *sqlcgen.Queries, operationID, environmentID string, runtimeGen int64, mode string, deadline time.Duration, now time.Time) error {
	if deadline <= 0 {
		return fmt.Errorf("exposure drain deadline is required")
	}
	if runtimeGen < 1 {
		runtimeGen = 1
	}
	if mode == "" {
		mode = "PLANNED"
	}
	_, err := q.GetExposureDrainByOperation(ctx, operationID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return q.InsertExposureDrain(ctx, sqlcgen.InsertExposureDrainParams{
		OperationID: operationID, EnvironmentID: environmentID, RuntimeGeneration: runtimeGen, Mode: mode,
		DrainDeadlineMs: deadline.Milliseconds(), DrainDeadlineAt: now.Add(deadline).UTC().Format(time.RFC3339Nano),
		CreatedAt: now.UTC().Format(time.RFC3339Nano),
	})
}

func (s *Service) view(ctx context.Context, id string) (*apiv1.ServiceExposure, error) {
	row, err := s.DB.Queries().GetServiceExposure(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := &apiv1.ServiceExposure{
		Id: row.ID, ProjectId: row.ProjectID, EnvironmentId: row.EnvironmentID, DefinitionId: row.DefinitionID,
		Alias: row.Alias, Mode: row.Mode, Scope: row.Scope, DesiredState: row.DesiredState,
		ObservedState: row.ObservedState, Generation: row.Generation, CreatedAt: row.CreatedAt, BindAddr: "127.0.0.1",
	}
	listener, err := s.DB.Queries().GetLiveListenerByExposure(ctx, row.ID)
	if err == nil {
		out.HostPort = listener.HostPort
		out.BindAddr = listener.BindAddr
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

func (s *Service) setObserved(ctx context.Context, exposure sqlcgen.ServiceExposure, next ExposureObserved) error {
	current, err := s.DB.Queries().GetServiceExposure(ctx, exposure.ID)
	if err != nil {
		return err
	}
	if current.ObservedState == string(next) {
		return nil
	}
	if !ApplyObserved(ExposureObserved(current.ObservedState), next) {
		return fmt.Errorf("exposure observed %s cannot become %s", current.ObservedState, next)
	}
	_, err = s.DB.Queries().UpdateExposureObserved(ctx, sqlcgen.UpdateExposureObservedParams{
		ObservedState: string(next), ID: current.ID, ObservedState_2: current.ObservedState,
	})
	return err
}

func (s *Service) moveListener(ctx context.Context, listener sqlcgen.ListenerReservation, next ListenerState) error {
	if listener.State == string(next) {
		return nil
	}
	if !ApplyListener(ListenerState(listener.State), next) {
		return fmt.Errorf("listener %s cannot become %s", listener.State, next)
	}
	_, err := s.DB.Queries().UpdateListenerState(ctx, sqlcgen.UpdateListenerStateParams{
		State: string(next), ID: listener.ID, State_2: listener.State,
	})
	return err
}

func (s *Service) moveRoute(ctx context.Context, id string, from, to RouteState) error {
	if from == to {
		return nil
	}
	if !ApplyRoute(from, to) {
		from = RouteUnknown
		if !ApplyRoute(from, to) {
			return fmt.Errorf("route cannot become %s", to)
		}
		_, _ = s.DB.Queries().UpdateRouteState(ctx, sqlcgen.UpdateRouteStateParams{State: string(RouteUnknown), ID: id, State_2: string(from)})
	}
	_, err := s.DB.Queries().UpdateRouteState(ctx, sqlcgen.UpdateRouteStateParams{State: string(to), ID: id, State_2: string(from)})
	return err
}

func (s *Service) moveGrant(ctx context.Context, id string, from, to GrantState) error {
	if from == to {
		return nil
	}
	if !ApplyGrant(from, to) {
		return fmt.Errorf("grant %s cannot become %s", from, to)
	}
	_, err := s.DB.Queries().UpdateGrantState(ctx, sqlcgen.UpdateGrantStateParams{State: string(to), ID: id, State_2: string(from)})
	return err
}

func fingerprint(parts ...string) []byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q", parts)))
	return sum[:]
}
