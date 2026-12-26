package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

var bridgeQuarantine = map[string]bool{"drift": true, "bridge_mismatch": true, "bridge_unverified": true}

// RecoverNetwork rebuilds one quarantined bridge on its saved subnet. The
// quarantine stays until the new generation and its policy are verified.
func (s *networkService) RecoverNetwork(ctx context.Context, id, key string) (*apiv1.NetworkResource, error) {
	if id == "" || key == "" {
		return nil, fmt.Errorf("network id and idempotency key are required: %w", admission.ErrRejected)
	}
	if s.Bridges == nil || s.Timeout <= 0 || s.Apply == nil {
		return nil, fmt.Errorf("broker, removal timeout, and firewall helper are required: %w", admission.ErrRejected)
	}
	if err := store.RequireOpen(ctx, s.DB.Queries()); err != nil {
		return nil, err
	}
	res, err := s.DB.Queries().GetNetworkResource(ctx, id)
	if err != nil {
		return nil, err
	}
	fp := recoverFingerprint(id)
	var stored sqlcgen.NetworkRequest
	err = s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		got, err := q.GetNetworkRequest(ctx, sqlcgen.GetNetworkRequestParams{
			ProjectID: res.ProjectID, OperationType: opNetworkRecover, IdempotencyKey: key,
		})
		if err == nil {
			stored = got
			if !bytes.Equal(got.Fingerprint, fp) || got.ResourceID != id {
				return errRequestConflict
			}
			return errResume
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := s.refuseRecover(ctx, q, res); err != nil {
			return err
		}
		stored, err = s.reserveRecover(ctx, q, res, key, fp)
		return err
	})
	if errors.Is(err, errRequestConflict) {
		return nil, fmt.Errorf("%w: %s", admission.ErrRejected, err)
	}
	if err != nil && !errors.Is(err, errResume) {
		return nil, err
	}
	return s.finishRecover(ctx, stored)
}

// ResumeRecovers continues a recover that was interrupted. RestoreNetworks
// skips a quarantined row, so a crash during recover is not repaired there.
func (s *networkService) ResumeRecovers(ctx context.Context) error {
	var first error
	for _, state := range []string{string(lifecycle.OpPending), string(lifecycle.OpExecuting), string(lifecycle.OpUncertain)} {
		rows, err := s.DB.Queries().ListOperationsByState(ctx, state)
		if err != nil {
			return err
		}
		for _, op := range rows {
			if op.OperationType != opNetworkRecover {
				continue
			}
			res, err := s.DB.Queries().GetNetworkResource(ctx, op.TargetID)
			if err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			stored, err := s.DB.Queries().GetNetworkRequest(ctx, sqlcgen.GetNetworkRequestParams{
				ProjectID: res.ProjectID, OperationType: opNetworkRecover, IdempotencyKey: op.IdempotencyKey,
			})
			if err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			if _, err := s.finishRecover(ctx, stored); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func (s *networkService) refuseRecover(ctx context.Context, q *sqlcgen.Queries, res sqlcgen.NetworkResource) error {
	if res.State == string(network.Deleted) {
		return fmt.Errorf("network %s is deleted: %w", res.ID, admission.ErrRejected)
	}
	open, err := s.openBridgeQuarantine(ctx, q, res.ID)
	if err != nil {
		return err
	}
	if !open && res.State != string(network.RecoveryRequired) && res.State != string(network.Provisioning) {
		return fmt.Errorf("network %s has no bridge quarantine to recover: %w", res.ID, admission.ErrRejected)
	}
	if res.State != string(network.Ready) && res.State != string(network.Degraded) &&
		res.State != string(network.RecoveryRequired) && res.State != string(network.Provisioning) {
		return fmt.Errorf("network %s cannot be recovered from %s: %w", res.ID, res.State, admission.ErrRejected)
	}
	prev, err := s.previousInstanceQ(ctx, q, res)
	if err != nil {
		return fmt.Errorf("%w: %s", admission.ErrRejected, err)
	}
	if err := s.refuseForeignBridge(ctx, res, prev); err != nil {
		return err
	}
	if res.State == string(network.Ready) || res.State == string(network.Degraded) {
		if err := s.refuseRunningAttachments(ctx, q, res.ID); err != nil {
			return err
		}
	}
	saved, err := network.ParseCIDR(prev.Subnet)
	if err != nil {
		return err
	}
	if saved.Start < s.Pool.Start || saved.End > s.Pool.End {
		return fmt.Errorf("subnet %s is outside the pool: %w", prev.Subnet, admission.ErrRejected)
	}
	routes, err := s.hostRouteList()
	if err != nil {
		return err
	}
	for _, route := range routes {
		if network.Overlaps(saved, route) {
			return fmt.Errorf("subnet %s overlaps a host route: %w", prev.Subnet, admission.ErrRejected)
		}
	}
	return nil
}

func (s *networkService) reserveRecover(ctx context.Context, q *sqlcgen.Queries, res sqlcgen.NetworkResource, key string, fp []byte) (sqlcgen.NetworkRequest, error) {
	prev, err := s.previousInstanceQ(ctx, q, res)
	if err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	opID := s.NewID()
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	next := res.Generation + 1
	if res.State == string(network.RecoveryRequired) || res.State == string(network.Provisioning) {
		next = res.Generation
	}
	opReq := &apiv1.OperationRequest{
		OperationType: opNetworkRecover, TargetId: res.ID, ProjectId: res.ProjectID,
		NetworkName: res.Name, NetworkProfile: res.Profile, Subnet: prev.Subnet,
		BridgeDevice: prev.BridgeName, ExpectedGeneration: next,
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
		ID: opID, ScopeType: "NETWORK", ScopeID: res.ID, IdempotencyKey: key,
		Fingerprint: journalFP, Payload: payload, State: string(lifecycle.OpPending),
		OperationType: opNetworkRecover, TargetID: res.ID, Revision: 1, CreatedAt: stamp,
	}); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	row := sqlcgen.NetworkRequest{
		ProjectID: res.ProjectID, OperationType: opNetworkRecover, IdempotencyKey: key,
		Fingerprint: fp, ResourceID: res.ID, OperationID: opID, CreatedAt: stamp,
	}
	if err := q.InsertNetworkRequest(ctx, sqlcgen.InsertNetworkRequestParams(row)); err != nil {
		return sqlcgen.NetworkRequest{}, err
	}
	return row, nil
}

func (s *networkService) finishRecover(ctx context.Context, req sqlcgen.NetworkRequest) (*apiv1.NetworkResource, error) {
	q := s.DB.Queries()
	op, err := q.GetOperation(ctx, req.OperationID)
	if err != nil {
		return nil, err
	}
	res, err := q.GetNetworkResource(ctx, req.ResourceID)
	if err != nil {
		return nil, err
	}
	if op.State == string(lifecycle.OpSucceeded) && res.State == string(network.Ready) && res.Quarantined == 0 {
		return resourceProto(res), nil
	}
	if op.State == string(lifecycle.OpFailed) || op.State == string(lifecycle.OpAborted) {
		return nil, fmt.Errorf("network recover %s is %s", op.ID, op.State)
	}
	if err := s.refuseRecoverResume(ctx, res); err != nil {
		return nil, err
	}
	spec, err := journal.BridgeOf(op)
	if err != nil {
		return nil, err
	}
	if op.State == string(lifecycle.OpPending) {
		op, err = s.observe(ctx, op, lifecycle.OpAuthorize)
		if err != nil {
			return nil, err
		}
	}
	if err := s.bumpRecoverGeneration(ctx, res, spec); err != nil {
		return nil, err
	}
	if err := journal.Hit("after_recover_generation"); err != nil {
		return nil, err
	}
	res, err = q.GetNetworkResource(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	if err := s.retireOwnBridge(ctx, res, spec); err != nil {
		_, _ = s.observe(ctx, op, lifecycle.OpAmbiguous)
		return nil, err
	}
	effect := journal.NewBridgeEffect(s.Bridges, s.Timeout)
	if err := effect.Do(ctx, op); err != nil {
		view, ierr := s.Bridges.InspectBridge(ctx, spec)
		if ierr != nil || !view.Present {
			_, _ = s.observe(ctx, op, lifecycle.OpAmbiguous)
			return nil, err
		}
	}
	view, err := s.Bridges.InspectBridge(ctx, spec)
	if err != nil || !view.Present || view.ID == "" || view.Subnet != spec.Subnet || view.ProjectID != spec.ProjectID || view.ResourceID != spec.ResourceID || view.Generation != spec.Generation {
		_, _ = s.observe(ctx, op, lifecycle.OpAmbiguous)
		return nil, fmt.Errorf("bridge inspection did not match the recovered network: %w", admission.ErrRejected)
	}
	if err := s.ensureInstance(ctx, res, spec, view.ID); err != nil {
		return nil, err
	}
	res, err = q.GetNetworkResource(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	if res.State != string(network.Ready) {
		if err := s.replaceStoppedContainers(ctx, res, op.ID); err != nil {
			return nil, err
		}
	}
	if err := journal.Hit("after_recover_containers"); err != nil {
		return nil, err
	}
	res, err = q.GetNetworkResource(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	if res.State == string(network.RecoveryRequired) {
		if err := s.moveNetwork(ctx, res.ID, network.RecoveryRequired, network.EvProvision); err != nil {
			return nil, err
		}
		res.State = string(network.Provisioning)
	}
	if res.State == string(network.Provisioning) {
		if err := s.finishProvision(ctx, res, spec); err != nil {
			return nil, err
		}
	}
	if err := journal.Hit("after_recover_policy"); err != nil {
		return nil, err
	}
	if err := s.releaseBridgeQuarantine(ctx, res.ID); err != nil {
		return nil, err
	}
	if err := journal.Hit("after_recover_release"); err != nil {
		return nil, err
	}
	op, err = q.GetOperation(ctx, req.OperationID)
	if err != nil {
		return nil, err
	}
	if op.State == string(lifecycle.OpExecuting) {
		if _, err := s.observe(ctx, op, lifecycle.OpVerified); err != nil {
			return nil, err
		}
	} else if op.State == string(lifecycle.OpUncertain) {
		if _, err := s.observe(ctx, op, lifecycle.OpDiscovered); err != nil {
			return nil, err
		}
	}
	res, err = q.GetNetworkResource(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	return resourceProto(res), nil
}

func (s *networkService) refuseRecoverResume(ctx context.Context, res sqlcgen.NetworkResource) error {
	if err := store.RequireOpen(ctx, s.DB.Queries()); err != nil {
		return err
	}
	prev, err := s.previousInstance(ctx, res)
	if err != nil {
		return err
	}
	if err := s.refuseForeignBridge(ctx, res, prev); err != nil {
		return err
	}
	saved, err := network.ParseCIDR(prev.Subnet)
	if err != nil {
		return err
	}
	routes, err := s.hostRouteList()
	if err != nil {
		return err
	}
	for _, route := range routes {
		if network.Overlaps(saved, route) {
			return fmt.Errorf("subnet %s overlaps a host route: %w", prev.Subnet, admission.ErrRejected)
		}
	}
	return nil
}

func (s *networkService) bumpRecoverGeneration(ctx context.Context, res sqlcgen.NetworkResource, spec journal.BridgeSpec) error {
	want, err := strconv.ParseInt(spec.Generation, 10, 64)
	if err != nil {
		return err
	}
	if res.Generation == want && (res.State == string(network.RecoveryRequired) || res.State == string(network.Provisioning) || res.State == string(network.Ready)) {
		return nil
	}
	if res.Generation+1 != want {
		return fmt.Errorf("network %s generation %d does not match recover generation %d", res.ID, res.Generation, want)
	}
	if _, ok := network.ApplyNetwork(network.State(res.State), network.EvRecover); !ok && res.State != string(network.RecoveryRequired) {
		return fmt.Errorf("network %s cannot recover from %s", res.ID, res.State)
	}
	rows, err := s.DB.Queries().RecoverNetworkResource(ctx, sqlcgen.RecoverNetworkResourceParams{ID: res.ID, State: res.State})
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("network %s was not moved to recovery", res.ID)
	}
	return nil
}

func (s *networkService) retireOwnBridge(ctx context.Context, res sqlcgen.NetworkResource, spec journal.BridgeSpec) error {
	prev, err := s.previousInstance(ctx, res)
	if err != nil {
		return err
	}
	names := []string{prev.DockerID, res.Name, prev.BridgeName}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		view, err := s.Bridges.InspectBridge(ctx, journal.BridgeSpec{Name: name, ProjectID: res.ProjectID, ResourceID: res.ID})
		if err != nil {
			return err
		}
		if !view.Present {
			continue
		}
		if view.ResourceID != res.ID || view.ProjectID != res.ProjectID {
			return fmt.Errorf("foreign bridge still exists: %w", admission.ErrRejected)
		}
		if view.Generation == spec.Generation && view.Subnet == spec.Subnet {
			continue
		}
		if err := s.Bridges.RemoveBridge(ctx, name, s.Timeout); err != nil {
			return err
		}
		gone, err := s.Bridges.InspectBridge(ctx, journal.BridgeSpec{Name: name})
		if err != nil || gone.Present {
			return fmt.Errorf("previous bridge was not removed")
		}
	}
	return nil
}

func (s *networkService) refuseForeignBridge(ctx context.Context, res sqlcgen.NetworkResource, prev sqlcgen.NetworkInstance) error {
	names := []string{prev.DockerID, res.Name, prev.BridgeName}
	seen := map[string]bool{}
	labeled := false
	for _, name := range names {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		view, err := s.Bridges.InspectBridge(ctx, journal.BridgeSpec{Name: name, ProjectID: res.ProjectID, ResourceID: res.ID})
		if err != nil {
			return err
		}
		if !view.Present {
			continue
		}
		if view.ResourceID != res.ID || view.ProjectID != res.ProjectID {
			return fmt.Errorf("foreign bridge still exists: %w", admission.ErrRejected)
		}
		labeled = true
	}
	// Docker inspect uses the network name or id. A replacement that kept the
	// Linux bridge under another Docker name is still a foreign bridge.
	if !labeled && s.bridgeDevicePresent(prev.BridgeName) {
		return fmt.Errorf("foreign bridge still exists: %w", admission.ErrRejected)
	}
	return nil
}

func (s *networkService) bridgeDevicePresent(name string) bool {
	if name == "" {
		return false
	}
	if s.BridgePresent != nil {
		return s.BridgePresent(name)
	}
	_, err := os.Stat("/sys/class/net/" + name)
	return err == nil
}

func (s *networkService) refuseRunningAttachments(ctx context.Context, q *sqlcgen.Queries, networkID string) error {
	rows, err := q.ListNetworkBindings(ctx, networkID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		env, err := q.GetEnvironment(ctx, row.EnvironmentID)
		if err != nil {
			return err
		}
		if env.ObservedState != string(lifecycle.EnvStopped) && env.ObservedState != string(lifecycle.EnvAbsent) {
			return fmt.Errorf("environment %s is not stopped: %w", env.ID, admission.ErrRejected)
		}
	}
	return nil
}

func (s *networkService) replaceStoppedContainers(ctx context.Context, res sqlcgen.NetworkResource, operationID string) error {
	rows, err := s.DB.Queries().ListNetworkBindings(ctx, res.ID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		env, err := s.DB.Queries().GetEnvironment(ctx, row.EnvironmentID)
		if err != nil {
			return err
		}
		if env.ObservedState == string(lifecycle.EnvAbsent) {
			continue
		}
		if _, err := s.DB.Queries().GetLatestRuntime(ctx, env.ID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		if env.DesiredImage == nil || env.DesiredCpuMillis == nil || env.DesiredMemoryBytes == nil || env.DesiredPids == nil {
			return fmt.Errorf("environment %s has no stored limits: %w", env.ID, admission.ErrRejected)
		}
		if s.Recreate == nil {
			return fmt.Errorf("environment recreate is required")
		}
		key := operationID + ":" + env.ID
		if err := s.Recreate(ctx, key, env.ProjectID, env.Name, *env.DesiredImage, *env.DesiredCpuMillis, *env.DesiredMemoryBytes, *env.DesiredPids); err != nil {
			return err
		}
		if err := s.waitRuntimeGone(ctx, env.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *networkService) waitRuntimeGone(ctx context.Context, environmentID string) error {
	for {
		env, err := s.DB.Queries().GetEnvironment(ctx, environmentID)
		if err != nil {
			return err
		}
		if env.ObservedState == string(lifecycle.EnvAbsent) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *networkService) releaseBridgeQuarantine(ctx context.Context, networkID string) error {
	rows, err := s.DB.Queries().ListOpenQuarantines(ctx)
	if err != nil {
		return err
	}
	release := map[string]bool{}
	for _, row := range rows {
		if row.ResourceID == networkID && (bridgeQuarantine[row.Reason] || row.Reason == "policy_unverified") {
			release[row.ID] = true
		}
	}
	if len(release) == 0 {
		return nil
	}
	return s.syncQuarantine(ctx, release)
}

func (s *networkService) openBridgeQuarantine(ctx context.Context, q *sqlcgen.Queries, networkID string) (bool, error) {
	rows, err := q.ListOpenQuarantines(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.ResourceID == networkID && bridgeQuarantine[row.Reason] {
			return true, nil
		}
	}
	return false, nil
}

func (s *networkService) hostRouteList() ([]network.Interval, error) {
	if s.Routes != nil {
		return s.Routes()
	}
	return hostRoutes()
}

func recoverFingerprint(id string) []byte {
	return requestFingerprint("", id, "recover")
}
