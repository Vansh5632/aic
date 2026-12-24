package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/gateway"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const opNetworkCreate = "NETWORK_CREATE"

var errResume = errors.New("resume stored network request")
var errRequestConflict = errors.New("network request conflicts with a stored fingerprint")

// networkService records network intent, then asks the broker and the firewall
// helper to realize it. A bridge acknowledgement is not a successful create.
type networkService struct {
	DB                   *store.DB
	Bridges              journal.Bridges
	Pool                 network.Interval
	Prefix               int
	BridgePrefix         string
	Extra                []network.Interval
	Hooks                network.Hooks
	BootInet             string
	BootBridge           string
	QuarantineInet       string
	QuarantineBridge     string
	Resolver             string
	Timeout              time.Duration
	Apply                func(string) ([]byte, error)
	RetireBoot           func() error
	Now                  func() time.Time
	NewID                func() string
	GatewayUID           uint32
	BridgeOutputIdentity bool
	Exposures            exposureRetirer
	DrainDeadline        time.Duration
	policyMu             sync.Mutex
}

type exposureRetirer interface {
	RetireNetwork(ctx context.Context, networkID, mode string, deadline time.Time) error
	Reconcile(ctx context.Context) error
}

func (s *networkService) CreateNetwork(ctx context.Context, req *apiv1.CreateNetworkRequest) (*apiv1.NetworkResource, error) {
	if req.GetIdempotencyKey() == "" || req.GetProjectId() == "" || req.GetName() == "" {
		return nil, fmt.Errorf("idempotency key, project, and name are required: %w", admission.ErrRejected)
	}
	if req.GetProfile() != "INTERNAL" && req.GetProfile() != "INTERNET_ENABLED" {
		return nil, fmt.Errorf("profile must be INTERNAL or INTERNET_ENABLED: %w", admission.ErrRejected)
	}
	if s.Timeout <= 0 || s.Apply == nil || s.Bridges == nil || s.Prefix <= 0 {
		return nil, fmt.Errorf("network timeout, firewall helper, and broker are required: %w", admission.ErrRejected)
	}
	if err := network.ValidBridgePrefix(s.BridgePrefix); err != nil {
		return nil, fmt.Errorf("%w: %s", admission.ErrRejected, err)
	}
	if s.BootInet == "" || s.BootBridge == "" || s.QuarantineInet == "" || s.QuarantineBridge == "" {
		return nil, fmt.Errorf("boot and quarantine table names are required: %w", admission.ErrRejected)
	}
	fp := requestFingerprint(req.GetProjectId(), req.GetName(), req.GetProfile())
	var stored sqlcgen.NetworkRequest
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		got, err := q.GetNetworkRequest(ctx, sqlcgen.GetNetworkRequestParams{
			ProjectID: req.GetProjectId(), OperationType: opNetworkCreate, IdempotencyKey: req.GetIdempotencyKey(),
		})
		if err == nil {
			stored = got
			if !bytes.Equal(got.Fingerprint, fp) {
				return errRequestConflict
			}
			return errResume
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		stored, err = s.reserveNetwork(ctx, q, req, fp)
		return err
	})
	if errors.Is(err, errRequestConflict) {
		return nil, fmt.Errorf("%w: %s", admission.ErrRejected, err)
	}
	if err != nil && !errors.Is(err, errResume) {
		return nil, err
	}
	return s.finishNetwork(ctx, stored)
}

func (s *networkService) reserveNetwork(ctx context.Context, q *sqlcgen.Queries, req *apiv1.CreateNetworkRequest, fp []byte) (sqlcgen.NetworkRequest, error) {
	id := s.NewID()
	opID := s.NewID()
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	bridge, err := network.BridgeName(s.BridgePrefix, id)
	if err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: id, ProjectID: req.GetProjectId(), Name: req.GetName(), Profile: req.GetProfile(),
		State: string(network.Allocating), Generation: 1, Quarantined: 0, CreatedAt: stamp,
	}); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	if _, err := q.UpdateNetworkState(ctx, sqlcgen.UpdateNetworkStateParams{
		State: string(network.Provisioning), ID: id, State_2: string(network.Allocating),
	}); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	occupied, err := q.ListOccupiedSubnets(ctx)
	if err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	used := append([]network.Interval{}, s.Extra...)
	for _, row := range occupied {
		used = append(used, network.Interval{Start: uint32(row.StartAddr), End: uint32(row.EndAddr)})
	}
	chosen, err := network.FirstFit(s.Pool, s.Prefix, network.Conflicts(used))
	if err != nil {
		return sqlcgen.NetworkRequest{}, fmt.Errorf("%w: %s", admission.ErrRejected, err)
	}
	cidr, err := chosen.Format()
	if err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	if err := q.InsertSubnetAllocation(ctx, sqlcgen.InsertSubnetAllocationParams{
		ID: s.NewID(), ProjectID: req.GetProjectId(), NetworkID: id,
		StartAddr: int64(chosen.Start), EndAddr: int64(chosen.End), Prefix: int64(s.Prefix),
		State: string(network.SubnetReserved), CreatedAt: stamp,
	}); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	if _, err := q.UpdateSubnetState(ctx, sqlcgen.UpdateSubnetStateParams{
		State: string(network.SubnetAllocated), NetworkID: id, State_2: string(network.SubnetReserved),
	}); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	opReq := &apiv1.OperationRequest{
		OperationType: opNetworkCreate, TargetId: id, ProjectId: req.GetProjectId(),
		NetworkName: req.GetName(), NetworkProfile: req.GetProfile(), Subnet: cidr,
		BridgeDevice: bridge, ExpectedGeneration: 1,
	}
	payload, err := proto.Marshal(opReq)
	if err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	journalFP, err := journal.Fingerprint(opReq)
	if err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: opID, ScopeType: "NETWORK", ScopeID: id, IdempotencyKey: req.GetIdempotencyKey(),
		Fingerprint: journalFP, Payload: payload, State: string(lifecycle.OpPending),
		OperationType: opNetworkCreate, TargetID: id, Revision: 1, CreatedAt: stamp,
	}); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	row := sqlcgen.NetworkRequest{
		ProjectID: req.GetProjectId(), OperationType: opNetworkCreate, IdempotencyKey: req.GetIdempotencyKey(),
		Fingerprint: fp, ResourceID: id, OperationID: opID, CreatedAt: stamp,
	}
	if err := q.InsertNetworkRequest(ctx, sqlcgen.InsertNetworkRequestParams(row)); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	return row, nil
}

func (s *networkService) finishNetwork(ctx context.Context, req sqlcgen.NetworkRequest) (*apiv1.NetworkResource, error) {
	q := s.DB.Queries()
	op, err := q.GetOperation(ctx, req.OperationID)
	if err != nil {
		return nil, err
	}
	res, err := q.GetNetworkResource(ctx, req.ResourceID)
	if err != nil {
		return nil, err
	}
	if op.State == string(lifecycle.OpSucceeded) && res.State == string(network.Ready) {
		return resourceProto(res), nil
	}
	if op.State == string(lifecycle.OpFailed) || op.State == string(lifecycle.OpAborted) || op.State == string(lifecycle.OpUncertain) {
		return nil, fmt.Errorf("network operation %s is %s", op.ID, op.State)
	}
	policy, perr := q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: res.ID, Generation: res.Generation})
	if perr == nil && policy.State == "REJECTED" {
		return nil, fmt.Errorf("policy was not verified")
	}
	if perr == nil && verifiedPolicy(policy) && res.State == string(network.Ready) {
		return resourceProto(res), nil
	}
	spec, err := journal.BridgeOf(op)
	if err != nil {
		return nil, err
	}
	effect := journal.NewBridgeEffect(s.Bridges, s.Timeout)
	if op.State == string(lifecycle.OpPending) {
		if err := effect.Do(ctx, op); err != nil {
			view, ierr := s.Bridges.InspectBridge(ctx, spec)
			if ierr != nil || view.Present {
				moved, oerr := s.observe(ctx, op, lifecycle.OpAuthorize)
				if oerr == nil {
					_, _ = s.observe(ctx, moved, lifecycle.OpAmbiguous)
				}
			}
			_ = s.noteQuarantine(ctx, res.ID, res.Generation, "bridge_unverified")
			return nil, err
		}
		op, err = s.observe(ctx, op, lifecycle.OpAuthorize)
		if err != nil {
			return nil, err
		}
	}
	view, err := s.Bridges.InspectBridge(ctx, spec)
	if err != nil || !view.Present || view.ID == "" || view.Subnet != spec.Subnet || view.ProjectID != spec.ProjectID || view.ResourceID != spec.ResourceID || view.Generation != spec.Generation {
		_, _ = s.observe(ctx, op, lifecycle.OpAmbiguous)
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "bridge_mismatch")
		return nil, fmt.Errorf("bridge inspection did not match the request: %w", admission.ErrRejected)
	}
	if err := s.ensureInstance(ctx, res, spec, view.ID); err != nil {
		return nil, err
	}
	body, _, err := s.compile(ctx, res.Profile, spec.Subnet, spec.Bridge, nil)
	if err != nil {
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return nil, err
	}
	source := digestHex([]byte(body))
	if perr != nil {
		if !errors.Is(perr, sql.ErrNoRows) {
			return nil, perr
		}
		if err := q.InsertPolicyInstance(ctx, sqlcgen.InsertPolicyInstanceParams{
			ID: s.NewID(), ProjectID: res.ProjectID, NetworkID: res.ID, Generation: res.Generation,
			Digest: source, State: "PENDING", CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			return nil, err
		}
		policy, err = q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: res.ID, Generation: res.Generation})
		if err != nil {
			return nil, err
		}
	}
	observed, err := s.Apply(body)
	if err != nil {
		_ = s.rejectPolicy(ctx, policy, source, digestHex([]byte(err.Error())))
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return nil, fmt.Errorf("policy was not verified: %w", err)
	}
	parsed, err := network.ParseNFTJSON(observed)
	if err != nil {
		_ = s.rejectPolicy(ctx, policy, source, digestHex(observed))
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return nil, fmt.Errorf("policy observation was not parsed: %w", err)
	}
	snap, err := s.snapshot(ctx, res.Profile, spec.Subnet, spec.Bridge, nil)
	if err != nil {
		return nil, err
	}
	if err := network.RulesCover(snap, parsed); err != nil {
		_ = s.rejectPolicy(ctx, policy, source, digestHex(observed))
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return nil, fmt.Errorf("policy observation does not cover the network: %w", err)
	}
	if s.RetireBoot == nil {
		_ = s.rejectPolicy(ctx, policy, source, digestHex(observed))
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "boot_guard")
		return nil, fmt.Errorf("boot guard was not retired: %w", admission.ErrRejected)
	}
	if err := s.RetireBoot(); err != nil {
		_ = s.rejectPolicy(ctx, policy, source, digestHex(observed))
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "boot_guard")
		return nil, fmt.Errorf("boot guard was not retired: %w", err)
	}
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	rows, err := q.UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
		State: "VERIFIED", Digest: source, SourceDigest: source, ObservedDigest: digestHex(observed),
		VerifiedAt: stamp, ID: policy.ID, State_2: policy.State,
	})
	if err != nil || rows != 1 {
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return nil, fmt.Errorf("policy verification was not recorded")
	}
	if res.State == string(network.Provisioning) {
		if err := s.moveNetwork(ctx, res.ID, network.Provisioning, network.EvVerified); err != nil {
			return nil, err
		}
	}
	if _, err := s.observe(ctx, op, lifecycle.OpVerified); err != nil {
		return nil, err
	}
	res, err = q.GetNetworkResource(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	return resourceProto(res), nil
}

func (s *networkService) compile(ctx context.Context, profile, cidr, bridge string, endpoints []network.EndpointIdentity) (string, []network.Rule, error) {
	snap, err := s.snapshot(ctx, profile, cidr, bridge, endpoints)
	if err != nil {
		return "", nil, err
	}
	return network.Compile(snap)
}

func (s *networkService) snapshot(ctx context.Context, profile, cidr, bridge string, endpoints []network.EndpointIdentity) (network.PolicySnapshot, error) {
	gateway, err := network.Gateway(cidr)
	if err != nil {
		return network.PolicySnapshot{}, err
	}
	protected := append([]string{}, network.SpecialUse()...)
	for _, extra := range s.Extra {
		text, err := extra.Format()
		if err != nil {
			return network.PolicySnapshot{}, err
		}
		protected = append(protected, text)
	}
	managed := []network.ManagedNet{{Prefix: cidr, Gateway: gateway, Bridge: bridge, Profile: profile}}
	all := append([]network.EndpointIdentity{}, endpoints...)
	others, extraEndpoints, err := s.otherLiveNetworks(ctx, cidr)
	if err != nil {
		return network.PolicySnapshot{}, err
	}
	managed = append(managed, others...)
	all = append(all, extraEndpoints...)
	snap := network.PolicySnapshot{
		Hooks: s.Hooks, BridgePrefix: s.BridgePrefix, Resolver: s.Resolver,
		Untouchable: []string{s.BootInet, s.BootBridge, s.QuarantineInet, s.QuarantineBridge},
		Managed:     managed, Protected: protected, Endpoints: all,
		GatewayUID: s.GatewayUID, BridgeOutputIdentity: s.BridgeOutputIdentity,
	}
	if err := s.loadGatewayPolicy(ctx, &snap); err != nil {
		return network.PolicySnapshot{}, err
	}
	return snap, nil
}

func (s *networkService) loadGatewayPolicy(ctx context.Context, snap *network.PolicySnapshot) error {
	if s.DB == nil || snap.GatewayUID == 0 {
		return nil
	}
	q := s.DB.Queries()
	listeners, err := q.ListLiveListenerReservations(ctx)
	if err != nil {
		return err
	}
	for _, row := range listeners {
		if row.State == "BOUND" || row.State == "BINDING" {
			snap.GatewayPorts = append(snap.GatewayPorts, int(row.HostPort))
		}
	}
	grants, err := q.ListLiveGatewayGrants(ctx)
	if err != nil {
		return err
	}
	for _, row := range grants {
		if row.State != "PENDING" && row.State != "VERIFIED" {
			continue
		}
		snap.GatewayGrants = append(snap.GatewayGrants, network.GatewayGrant{
			Bridge: row.Bridge, IfIndex: int(row.VethIndex), MAC: row.Mac, IP: row.Ipv4, Port: int(row.Port),
		})
	}
	return nil
}

// ReapplyPolicy compiles every live network plus the current gateway grants,
// applies the ruleset, and verifies the observed kernel policy.
func (s *networkService) ReapplyPolicy(ctx context.Context) error {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if s.Apply == nil {
		return fmt.Errorf("firewall helper is required")
	}
	instances, err := s.DB.Queries().ListNetworkInstances(ctx)
	if err != nil {
		return err
	}
	var profile, cidr, bridge string
	var endpoints []network.EndpointIdentity
	for _, inst := range instances {
		res, err := s.DB.Queries().GetNetworkResource(ctx, inst.NetworkID)
		if err != nil {
			return err
		}
		if res.State == string(network.Deleted) || inst.Generation != res.Generation {
			continue
		}
		if cidr == "" {
			profile, cidr, bridge = res.Profile, inst.Subnet, inst.BridgeName
			rows, err := s.DB.Queries().ListNetworkEndpoints(ctx, inst.NetworkID)
			if err != nil {
				return err
			}
			for _, row := range rows {
				endpoints = append(endpoints, network.EndpointIdentity{
					IfIndex: int(row.VethIndex), MAC: row.Mac, IP: row.Ipv4,
					Bridge: inst.BridgeName, Profile: res.Profile, Role: row.Role,
				})
			}
		}
	}
	if cidr == "" {
		return fmt.Errorf("no live network is available for a policy reapply")
	}
	snap, err := s.snapshot(ctx, profile, cidr, bridge, endpoints)
	if err != nil {
		return err
	}
	body, _, err := network.Compile(snap)
	if err != nil {
		return err
	}
	observed, err := s.Apply(body)
	if err != nil {
		return err
	}
	parsed, err := network.ParseNFTJSON(observed)
	if err != nil {
		return err
	}
	if err := network.RulesCover(snap, parsed); err != nil {
		return fmt.Errorf("observed policy does not cover the gateway grants: %w", err)
	}
	return nil
}

// otherLiveNetworks returns every current bridge except the one being compiled.
// The operational table is one ruleset and is flushed on each apply, so a
// create or authorization that names only its own prefix would erase the
// drops for the bridges that already exist.
func (s *networkService) otherLiveNetworks(ctx context.Context, currentPrefix string) ([]network.ManagedNet, []network.EndpointIdentity, error) {
	if s.DB == nil {
		return nil, nil, nil
	}
	instances, err := s.DB.Queries().ListNetworkInstances(ctx)
	if err != nil {
		return nil, nil, err
	}
	var managed []network.ManagedNet
	var endpoints []network.EndpointIdentity
	seen := map[string]bool{currentPrefix: true}
	for _, inst := range instances {
		if inst.Subnet == "" || inst.BridgeName == "" || seen[inst.Subnet] {
			continue
		}
		res, err := s.DB.Queries().GetNetworkResource(ctx, inst.NetworkID)
		if err != nil {
			return nil, nil, err
		}
		if res.State == string(network.Deleted) || inst.Generation != res.Generation {
			continue
		}
		gateway, err := network.Gateway(inst.Subnet)
		if err != nil {
			return nil, nil, err
		}
		seen[inst.Subnet] = true
		managed = append(managed, network.ManagedNet{
			Prefix: inst.Subnet, Gateway: gateway, Bridge: inst.BridgeName, Profile: res.Profile,
		})
		rows, err := s.DB.Queries().ListNetworkEndpoints(ctx, inst.NetworkID)
		if err != nil {
			return nil, nil, err
		}
		for _, row := range rows {
			endpoints = append(endpoints, network.EndpointIdentity{
				IfIndex: int(row.VethIndex), MAC: row.Mac, IP: row.Ipv4,
				Bridge: inst.BridgeName, Profile: res.Profile, Role: row.Role,
			})
		}
	}
	return managed, endpoints, nil
}

func (s *networkService) ensureInstance(ctx context.Context, res sqlcgen.NetworkResource, spec journal.BridgeSpec, dockerID string) error {
	q := s.DB.Queries()
	_, err := q.GetNetworkInstance(ctx, sqlcgen.GetNetworkInstanceParams{NetworkID: res.ID, Generation: res.Generation})
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return q.InsertNetworkInstance(ctx, sqlcgen.InsertNetworkInstanceParams{
		ID: s.NewID(), ProjectID: res.ProjectID, NetworkID: res.ID, Generation: res.Generation,
		DockerID: dockerID, Subnet: spec.Subnet, BridgeName: spec.Bridge, State: string(network.Provisioning),
		OperationID: spec.OperationID, CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (s *networkService) rejectPolicy(ctx context.Context, policy sqlcgen.PolicyInstance, source, observed string) error {
	if strings.EqualFold(source, "applied") || strings.EqualFold(observed, "applied") {
		return fmt.Errorf("policy digest must not be the literal applied")
	}
	_, err := s.DB.Queries().UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
		State: "REJECTED", Digest: source, SourceDigest: source, ObservedDigest: observed,
		ID: policy.ID, State_2: policy.State,
	})
	return err
}

func (s *networkService) observe(ctx context.Context, op sqlcgen.Operation, kind lifecycle.JournalEventKind) (sqlcgen.Operation, error) {
	tx := func(ctx context.Context, fn func(journal.Queries) error) error {
		return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error { return fn(q) })
	}
	return journal.Observe(ctx, tx, op, kind, 0, s.Now().UTC().Format(time.RFC3339Nano), string(kind))
}

func (s *networkService) moveNetwork(ctx context.Context, id string, from network.State, event network.Event) error {
	next, ok := network.ApplyNetwork(from, event)
	if !ok {
		return fmt.Errorf("network %s cannot %s", from, event)
	}
	rows, err := s.DB.Queries().UpdateNetworkState(ctx, sqlcgen.UpdateNetworkStateParams{State: string(next), ID: id, State_2: string(from)})
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("network %s was not in %s", id, from)
	}
	return nil
}

func (s *networkService) noteQuarantine(ctx context.Context, resourceID string, generation int64, reason string) error {
	q := s.DB.Queries()
	_, err := q.GetActiveQuarantine(ctx, sqlcgen.GetActiveQuarantineParams{ResourceID: resourceID, Reason: reason})
	if errors.Is(err, sql.ErrNoRows) {
		id := s.NewID()
		stamp := s.Now().UTC().Format(time.RFC3339Nano)
		if err := q.InsertQuarantineRecord(ctx, sqlcgen.InsertQuarantineRecordParams{
			ID: id, Scope: "NETWORK", ResourceID: resourceID, Generation: generation, Reason: reason,
			State: string(network.QRequested), DetectedAt: stamp,
		}); err != nil {
			return err
		}
		next, ok := network.ApplyQuarantine(network.QRequested, network.EvQFailed)
		if !ok {
			return fmt.Errorf("quarantine cannot record a failed apply")
		}
		if _, err := q.UpdateQuarantineState(ctx, sqlcgen.UpdateQuarantineStateParams{
			State: string(next), ID: id, State_2: string(network.QRequested),
		}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	n, err := q.CountOpenQuarantine(ctx, resourceID)
	if err != nil {
		return err
	}
	flag := int64(0)
	if n > 0 {
		flag = 1
	}
	_, err = q.SetNetworkQuarantine(ctx, sqlcgen.SetNetworkQuarantineParams{Quarantined: flag, ID: resourceID})
	if err != nil {
		return err
	}
	if s.Exposures != nil {
		return s.Exposures.RetireNetwork(ctx, resourceID, "EMERGENCY", s.Now().Add(s.DrainDeadline))
	}
	return nil
}

func (s *networkService) BindNetwork(ctx context.Context, req *apiv1.BindNetworkRequest) (string, string, error) {
	if req.GetRole() != "PRIVATE" && req.GetRole() != "SHARED" {
		return "", "", fmt.Errorf("role must be PRIVATE or SHARED: %w", admission.ErrRejected)
	}
	id := s.NewID()
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		return q.InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
			ID: id, ProjectID: req.GetProjectId(), EnvironmentID: req.GetEnvironmentId(), NetworkID: req.GetNetworkId(),
			Role: req.GetRole(), State: "ACTIVE", Generation: 1, CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
		})
	})
	if err != nil {
		return "", "", err
	}
	return id, "ACTIVE", nil
}

func (s *networkService) UnbindNetwork(ctx context.Context, req *apiv1.UnbindNetworkRequest) (string, string, error) {
	var binding sqlcgen.NetworkBinding
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		got, err := q.GetWorkloadBinding(ctx, req.GetEnvironmentId())
		if err != nil {
			return err
		}
		binding = got
		if binding.NetworkID != req.GetNetworkId() || binding.ProjectID != req.GetProjectId() {
			return fmt.Errorf("binding does not match the request: %w", admission.ErrRejected)
		}
		live, err := q.CountLiveAttachments(ctx, sqlcgen.CountLiveAttachmentsParams{
			EnvironmentID: req.GetEnvironmentId(), NetworkID: req.GetNetworkId(),
		})
		if err != nil {
			return err
		}
		if live > 0 {
			return fmt.Errorf("environment %s still has a live attachment: %w", req.GetEnvironmentId(), admission.ErrRejected)
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if s.Exposures != nil {
		if err := s.Exposures.RetireNetwork(ctx, req.GetNetworkId(), "EMERGENCY", s.Now().Add(s.DrainDeadline)); err != nil {
			return "", "", err
		}
	}
	err = s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		if _, err := q.UpdateNetworkBindingState(ctx, sqlcgen.UpdateNetworkBindingStateParams{State: "REVOKING", ID: binding.ID, State_2: binding.State}); err != nil {
			return err
		}
		_, err := q.UpdateNetworkBindingState(ctx, sqlcgen.UpdateNetworkBindingStateParams{State: "REMOVED", ID: binding.ID, State_2: "REVOKING"})
		return err
	})
	if err != nil {
		return "", "", err
	}
	return binding.ID, "REMOVED", nil
}

func (s *networkService) DeleteNetwork(ctx context.Context, id, key string) (*apiv1.NetworkResource, error) {
	if id == "" || key == "" {
		return nil, fmt.Errorf("network id and idempotency key are required: %w", admission.ErrRejected)
	}
	if s.Bridges == nil || s.Timeout <= 0 {
		return nil, fmt.Errorf("broker and removal timeout are required: %w", admission.ErrRejected)
	}
	if err := store.RequireOpen(ctx, s.DB.Queries()); err != nil {
		return nil, err
	}
	q := s.DB.Queries()
	res, err := q.GetNetworkResource(ctx, id)
	if err != nil {
		return nil, err
	}
	if res.State == string(network.Deleted) {
		return resourceProto(res), nil
	}
	active, err := q.CountActiveNetworkBindings(ctx, id)
	if err != nil {
		return nil, err
	}
	if active > 0 {
		return nil, fmt.Errorf("network %s still has a binding: %w", id, admission.ErrRejected)
	}
	if s.Exposures != nil {
		if err := s.Exposures.RetireNetwork(ctx, id, "EMERGENCY", s.Now().Add(s.DrainDeadline)); err != nil {
			return nil, err
		}
	}
	current := network.State(res.State)
	if _, ok := network.ApplyNetwork(current, network.EvDeleteRequested); !ok {
		return nil, fmt.Errorf("network state %s cannot be deleted: %w", res.State, admission.ErrRejected)
	}
	if err := s.moveNetwork(ctx, id, current, network.EvDeleteRequested); err != nil {
		return nil, err
	}
	if err := s.moveNetwork(ctx, id, network.DeleteRequested, network.EvDeleting); err != nil {
		return nil, err
	}
	view, err := s.Bridges.InspectBridge(ctx, journal.BridgeSpec{Name: res.Name, ProjectID: res.ProjectID, ResourceID: res.ID})
	if err != nil || view.Present {
		if removeErr := s.Bridges.RemoveBridge(ctx, res.Name, s.Timeout); removeErr != nil && err != nil {
			_ = s.moveNetwork(ctx, id, network.Deleting, network.EvAmbiguous)
			return nil, fmt.Errorf("bridge removal was not verified: %w", removeErr)
		}
		view, err = s.Bridges.InspectBridge(ctx, journal.BridgeSpec{Name: res.Name, ProjectID: res.ProjectID, ResourceID: res.ID})
	}
	if err != nil || view.Present {
		_ = s.moveNetwork(ctx, id, network.Deleting, network.EvAmbiguous)
		return nil, fmt.Errorf("bridge is still present: %w", admission.ErrRejected)
	}
	if err := s.releaseSubnet(ctx, id); err != nil {
		_ = s.moveNetwork(ctx, id, network.Deleting, network.EvAmbiguous)
		return nil, err
	}
	if err := s.moveNetwork(ctx, id, network.Deleting, network.EvDeleted); err != nil {
		return nil, err
	}
	res, err = q.GetNetworkResource(ctx, id)
	if err != nil {
		return nil, err
	}
	return resourceProto(res), nil
}

func (s *networkService) releaseSubnet(ctx context.Context, networkID string) error {
	q := s.DB.Queries()
	rows, err := q.UpdateSubnetState(ctx, sqlcgen.UpdateSubnetStateParams{
		State: string(network.SubnetReleasing), NetworkID: networkID, State_2: string(network.SubnetAllocated),
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		rows, err = q.UpdateSubnetState(ctx, sqlcgen.UpdateSubnetStateParams{
			State: string(network.SubnetReleasing), NetworkID: networkID, State_2: string(network.SubnetBlocked),
		})
		if err != nil || rows != 1 {
			return fmt.Errorf("subnet for %s cannot be released", networkID)
		}
	}
	rows, err = q.UpdateSubnetState(ctx, sqlcgen.UpdateSubnetStateParams{
		State: string(network.SubnetReleased), NetworkID: networkID, State_2: string(network.SubnetReleasing),
	})
	if err != nil || rows != 1 {
		return fmt.Errorf("subnet for %s was not released", networkID)
	}
	return nil
}

func (s *networkService) InspectNetwork(ctx context.Context, id string) (*apiv1.NetworkResource, error) {
	row, err := s.DB.Queries().GetNetworkResource(ctx, id)
	if err != nil {
		return nil, err
	}
	return resourceProto(row), nil
}

func (s *networkService) DeclareService(ctx context.Context, req *apiv1.DeclareServiceRequest) (string, string, error) {
	alias, err := network.Normalize(req.GetAlias())
	if err != nil {
		return "", "", fmt.Errorf("%w: %s", admission.ErrRejected, err)
	}
	if req.GetPort() <= 0 || req.GetProtocol() == "" || req.GetPath() == "" || req.GetSuccessStatus() <= 0 {
		return "", "", fmt.Errorf("port, protocol, path, and success status are required: %w", admission.ErrRejected)
	}
	id := s.NewID()
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	err = s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		if err := q.InsertAliasReservation(ctx, sqlcgen.InsertAliasReservationParams{
			ID: s.NewID(), ProjectID: req.GetProjectId(), NetworkID: req.GetNetworkId(), EnvironmentID: req.GetEnvironmentId(),
			NormalizedAlias: alias, State: "RESERVED", CreatedAt: stamp,
		}); err != nil {
			return err
		}
		return q.InsertServiceDefinition(ctx, sqlcgen.InsertServiceDefinitionParams{
			ID: id, ProjectID: req.GetProjectId(), EnvironmentID: req.GetEnvironmentId(), NetworkID: req.GetNetworkId(),
			Port: req.GetPort(), Protocol: req.GetProtocol(), Path: req.GetPath(), CreatedAt: stamp,
			Revision: 1, SuccessStatus: req.GetSuccessStatus(),
		})
	})
	if err != nil {
		return "", "", err
	}
	return id, alias, nil
}

func (s *networkService) inspectDrift(ctx context.Context) error {
	rows, err := s.DB.Queries().ListNetworkInstances(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		res, err := s.DB.Queries().GetNetworkResource(ctx, row.NetworkID)
		if err != nil {
			return err
		}
		if row.Generation != res.Generation {
			continue
		}
		name := row.DockerID
		if name == "" {
			name = row.BridgeName
		}
		view, err := s.Bridges.InspectBridge(ctx, journal.BridgeSpec{
			Name: name, ProjectID: row.ProjectID, ResourceID: row.NetworkID, Subnet: row.Subnet,
		})
		desired := network.BridgeView{
			DockerID: row.DockerID, Subnet: row.Subnet, ProjectID: row.ProjectID,
			ResourceID: row.NetworkID, Generation: strconv.FormatInt(row.Generation, 10), Present: true,
		}
		observed := network.BridgeView{
			DockerID: view.ID, Subnet: view.Subnet, ProjectID: view.ProjectID,
			ResourceID: view.ResourceID, Generation: view.Generation, Present: err == nil && view.Present,
		}
		if err != nil || network.Drifted(desired, observed) {
			_ = s.noteQuarantine(ctx, row.NetworkID, row.Generation, "drift")
		}
	}
	return nil
}

func (s *networkService) policyVerified(ctx context.Context, op sqlcgen.Operation) (bool, error) {
	spec, err := journal.BridgeOf(op)
	if err != nil {
		return false, err
	}
	gen, err := strconv.ParseInt(spec.Generation, 10, 64)
	if err != nil {
		return false, err
	}
	row, err := s.DB.Queries().GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: spec.ResourceID, Generation: gen})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return verifiedPolicy(row), nil
}

func (s *networkService) authorizePending(ctx context.Context) error {
	rows, err := s.DB.Queries().ListUnauthorizedAttachments(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := s.authorizeAttachment(ctx, row); err != nil {
			log.Printf("authorize %s: %v", row.EnvironmentID, err)
			continue
		}
	}
	return nil
}

func (s *networkService) authorizeAttachment(ctx context.Context, row sqlcgen.NetworkAttachment) error {
	if row.State != string(network.Attached) || row.Authorization != string(network.AuthPending) || row.VethIndex <= 0 || row.Ipv4 == "" || row.Mac == "" {
		return fmt.Errorf("attachment %s is missing a current identity", row.ID)
	}
	q := s.DB.Queries()
	res, err := q.GetNetworkResource(ctx, row.NetworkID)
	if err != nil {
		return err
	}
	if res.State != string(network.Ready) || res.Quarantined != 0 {
		return fmt.Errorf("network %s is not ready for authorization", res.ID)
	}
	inst, err := q.GetNetworkInstance(ctx, sqlcgen.GetNetworkInstanceParams{NetworkID: res.ID, Generation: res.Generation})
	if err != nil {
		return err
	}
	policy, err := q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: res.ID, Generation: res.Generation})
	if err != nil || !verifiedPolicy(policy) {
		return fmt.Errorf("policy for %s is not verified", res.ID)
	}
	attached, err := q.ListNetworkEndpoints(ctx, row.NetworkID)
	if err != nil {
		return err
	}
	endpoints := make([]network.EndpointIdentity, 0, len(attached))
	for _, item := range attached {
		endpoints = append(endpoints, network.EndpointIdentity{
			IfIndex: int(item.VethIndex), MAC: item.Mac, IP: item.Ipv4, Bridge: inst.BridgeName,
			Profile: res.Profile, Role: item.Role,
		})
	}
	body, _, err := s.compile(ctx, res.Profile, inst.Subnet, inst.BridgeName, endpoints)
	if err != nil {
		return err
	}
	if s.Apply == nil {
		return fmt.Errorf("firewall helper is required")
	}
	observed, err := s.Apply(body)
	if err != nil {
		return err
	}
	parsed, err := network.ParseNFTJSON(observed)
	snap, snapErr := s.snapshot(ctx, res.Profile, inst.Subnet, inst.BridgeName, endpoints)
	if err != nil || snapErr != nil || network.RulesCover(snap, parsed) != nil {
		_ = s.rejectPolicy(ctx, policy, digestHex([]byte(body)), digestHex(observed))
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "endpoint_unverified")
		if err != nil {
			return err
		}
		return fmt.Errorf("observed policy does not cover attachment %s", row.ID)
	}
	source := digestHex([]byte(body))
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	if _, err := q.UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
		State: "VERIFIED", Digest: source, SourceDigest: source, ObservedDigest: digestHex(observed),
		VerifiedAt: stamp, ID: policy.ID, State_2: policy.State,
	}); err != nil {
		return err
	}
	next, ok := network.ApplyAuthorization(network.Authorization(row.Authorization), network.EvAuthVerified)
	if !ok {
		return fmt.Errorf("attachment %s cannot be authorized", row.ID)
	}
	rows, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
		Authorization: string(next), PolicyGeneration: res.Generation, VerifiedAt: stamp,
		ID: row.ID, Authorization_2: row.Authorization,
	})
	if err != nil || rows != 1 {
		return fmt.Errorf("attachment %s authorization was not recorded", row.ID)
	}
	updated, err := q.GetNetworkAttachment(ctx, row.ID)
	if err != nil {
		return err
	}
	if err := gateway.MaterializeEndpoint(ctx, s.DB, s.NewID, updated, s.Now()); err != nil {
		return err
	}
	if s.Exposures != nil {
		_ = s.Exposures.Reconcile(ctx)
	}
	return nil
}

// RetireRuntime releases one generation's attachment after the container is gone.
// The address, MAC, and veth stay reserved until that absence is recorded.
func (s *networkService) RetireRuntime(ctx context.Context, environmentID, runtimeID string, generation int64) error {
	row, err := s.DB.Queries().GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{
		EnvironmentID: environmentID, Generation: generation,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.RuntimeID != runtimeID {
		return fmt.Errorf("attachment %s belongs to runtime %s", row.ID, row.RuntimeID)
	}
	if row.State == string(network.DetachedVerified) && row.Authorization == string(network.AuthRevoked) {
		return gateway.RetireEndpoint(ctx, s.DB, environmentID, s.Now())
	}
	q := s.DB.Queries()
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	auth := network.Authorization(row.Authorization)
	if auth == network.AuthPending {
		next, ok := network.ApplyAuthorization(auth, network.EvAuthUncertain)
		if !ok {
			return fmt.Errorf("attachment %s cannot leave %s", row.ID, auth)
		}
		if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
			Authorization: string(next), PolicyGeneration: row.PolicyGeneration, VerifiedAt: stamp,
			ID: row.ID, Authorization_2: row.Authorization,
		}); err != nil {
			return err
		}
		auth = next
		row.Authorization = string(next)
	}
	if auth == network.AuthAuthorized || auth == network.AuthUnknown {
		next, ok := network.ApplyAuthorization(auth, network.EvAuthRevoke)
		if !ok {
			return fmt.Errorf("attachment %s cannot revoke from %s", row.ID, auth)
		}
		if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
			Authorization: string(next), PolicyGeneration: row.PolicyGeneration, VerifiedAt: stamp,
			ID: row.ID, Authorization_2: row.Authorization,
		}); err != nil {
			return err
		}
		auth = next
		row.Authorization = string(next)
	}
	state := network.AttachmentState(row.State)
	if state == network.Attached {
		next, ok := network.ApplyAttachment(state, network.EvAttachDetach)
		if !ok {
			return fmt.Errorf("attachment %s cannot detach from %s", row.ID, state)
		}
		if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
			State: string(next), ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
		state = next
		row.State = string(next)
	} else if state != network.Detaching && state != network.DetachedVerified && state != network.AttachUnknown {
		if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
			State: string(network.AttachUnknown), ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
		state = network.AttachUnknown
		row.State = string(network.AttachUnknown)
	}
	if s.Apply != nil {
		if err := s.ReapplyPolicy(ctx); err != nil {
			return err
		}
	}
	if auth == network.AuthRevoking || auth == network.AuthUnknown {
		next, ok := network.ApplyAuthorization(auth, network.EvAuthAbsent)
		if !ok {
			return fmt.Errorf("attachment %s cannot finish revoke from %s", row.ID, auth)
		}
		if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
			Authorization: string(next), PolicyGeneration: row.PolicyGeneration, VerifiedAt: stamp,
			ID: row.ID, Authorization_2: row.Authorization,
		}); err != nil {
			return err
		}
	}
	if state == network.Detaching {
		next, ok := network.ApplyAttachment(state, network.EvAttachVerified)
		if !ok {
			return fmt.Errorf("attachment %s cannot finish detach", row.ID)
		}
		if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
			State: string(next), ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
	} else if state == network.AttachUnknown {
		next, ok := network.ApplyAttachment(state, network.EvAttachGone)
		if !ok {
			return fmt.Errorf("attachment %s cannot record absence", row.ID)
		}
		if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
			State: string(next), ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
	}
	return gateway.RetireEndpoint(ctx, s.DB, environmentID, s.Now())
}

func resourceProto(row sqlcgen.NetworkResource) *apiv1.NetworkResource {
	return &apiv1.NetworkResource{
		Id: row.ID, ProjectId: row.ProjectID, Name: row.Name, Profile: row.Profile, State: row.State,
		Generation: row.Generation, Quarantined: row.Quarantined != 0, CreatedAt: row.CreatedAt,
	}
}

func requestFingerprint(project, name, profile string) []byte {
	sum := sha256.Sum256([]byte(project + "\n" + name + "\n" + profile))
	return sum[:]
}

func digestHex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func verifiedPolicy(row sqlcgen.PolicyInstance) bool {
	if row.State != "VERIFIED" || strings.EqualFold(row.Digest, "applied") || strings.EqualFold(row.ObservedDigest, "applied") {
		return false
	}
	if len(row.Digest) != 64 || len(row.ObservedDigest) != 64 {
		return false
	}
	if _, err := hex.DecodeString(row.Digest); err != nil {
		return false
	}
	_, err := hex.DecodeString(row.ObservedDigest)
	return err == nil
}
