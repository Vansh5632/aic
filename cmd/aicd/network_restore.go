package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// RestoreNetworks provisions each restored network again. A subnet that is
// outside the pool or overlaps a host route stays in RECOVERY_REQUIRED.
func (s *networkService) RestoreNetworks(ctx context.Context) error {
	rows, err := s.DB.Queries().ListNetworkResources(ctx)
	if err != nil {
		return err
	}
	routes, err := hostRoutes()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Quarantined != 0 {
			continue
		}
		if row.State != string(network.RecoveryRequired) && row.State != string(network.Provisioning) {
			continue
		}
		restored, err := s.restoredNetwork(ctx, row)
		if err != nil || !restored {
			continue
		}
		if err := s.restoreOneNetwork(ctx, row, routes); err != nil {
			continue
		}
	}
	return nil
}

func (s *networkService) restoreOneNetwork(ctx context.Context, res sqlcgen.NetworkResource, routes []network.Interval) error {
	prev, err := s.previousInstance(ctx, res)
	if err != nil {
		return err
	}
	saved, err := network.ParseCIDR(prev.Subnet)
	if err != nil {
		return err
	}
	if saved.Start < s.Pool.Start || saved.End > s.Pool.End {
		return fmt.Errorf("subnet %s is outside the pool", prev.Subnet)
	}
	for _, route := range routes {
		if network.Overlaps(saved, route) {
			return fmt.Errorf("subnet %s overlaps a host route", prev.Subnet)
		}
	}
	if res.State == string(network.RecoveryRequired) {
		if err := s.moveNetwork(ctx, res.ID, network.RecoveryRequired, network.EvProvision); err != nil {
			return err
		}
		res.State = string(network.Provisioning)
	}
	bridge := prev.BridgeName
	if bridge == "" {
		bridge, err = network.BridgeName(s.BridgePrefix, res.ID)
		if err != nil {
			return err
		}
	}
	spec := journal.BridgeSpec{
		Name: bridge, ProjectID: res.ProjectID, ResourceID: res.ID,
		Generation: strconv.FormatInt(res.Generation, 10), OperationID: prev.OperationID,
		Subnet: prev.Subnet, Bridge: bridge, Internal: res.Profile == "INTERNAL", Timeout: s.Timeout,
	}
	if _, err := s.Bridges.CreateBridge(ctx, spec); err != nil {
		view, ierr := s.Bridges.InspectBridge(ctx, spec)
		if ierr != nil || !view.Present {
			_ = s.moveNetwork(ctx, res.ID, network.Provisioning, network.EvAmbiguous)
			return err
		}
	}
	view, err := s.Bridges.InspectBridge(ctx, spec)
	if err != nil || !view.Present {
		_ = s.moveNetwork(ctx, res.ID, network.Provisioning, network.EvAmbiguous)
		return fmt.Errorf("bridge inspection did not match the restored network")
	}
	if err := s.ensureInstance(ctx, res, spec, view.ID); err != nil {
		return err
	}
	return s.finishProvision(ctx, res, spec)
}

func (s *networkService) restoredNetwork(ctx context.Context, res sqlcgen.NetworkResource) (bool, error) {
	rows, err := s.DB.Queries().ListNetworkInstances(ctx)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.NetworkID == res.ID && row.Generation < res.Generation {
			return true, nil
		}
	}
	return false, nil
}

func (s *networkService) previousInstance(ctx context.Context, res sqlcgen.NetworkResource) (sqlcgen.NetworkInstance, error) {
	return s.previousInstanceQ(ctx, s.DB.Queries(), res)
}

func (s *networkService) previousInstanceQ(ctx context.Context, q *sqlcgen.Queries, res sqlcgen.NetworkResource) (sqlcgen.NetworkInstance, error) {
	rows, err := q.ListNetworkInstances(ctx)
	if err != nil {
		return sqlcgen.NetworkInstance{}, err
	}
	var best sqlcgen.NetworkInstance
	found := false
	for _, row := range rows {
		if row.NetworkID != res.ID {
			continue
		}
		if !found || row.Generation > best.Generation {
			best = row
			found = true
		}
	}
	if !found {
		return sqlcgen.NetworkInstance{}, fmt.Errorf("network %s has no saved subnet", res.ID)
	}
	return best, nil
}

func (s *networkService) finishProvision(ctx context.Context, res sqlcgen.NetworkResource, spec journal.BridgeSpec) error {
	body, _, err := s.compile(ctx, res.Profile, spec.Subnet, spec.Bridge, nil)
	if err != nil {
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return err
	}
	source := digestHex([]byte(body))
	q := s.DB.Queries()
	policy, err := q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: res.ID, Generation: res.Generation})
	if errors.Is(err, sql.ErrNoRows) {
		if err := q.InsertPolicyInstance(ctx, sqlcgen.InsertPolicyInstanceParams{
			ID: s.NewID(), ProjectID: res.ProjectID, NetworkID: res.ID, Generation: res.Generation,
			Digest: source, State: "PENDING", CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			return err
		}
		policy, err = q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: res.ID, Generation: res.Generation})
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	digests, err := s.applyPolicy(ctx)
	if err != nil {
		_ = s.rejectPolicy(ctx, policy, source, digests.observed)
		_ = s.noteQuarantine(ctx, res.ID, res.Generation, "policy_unverified")
		return err
	}
	if err := s.openGuard(); err != nil {
		_ = s.rejectPolicy(ctx, policy, source, digests.observed)
		return err
	}
	stamp := s.Now().UTC().Format(time.RFC3339Nano)
	if _, err := q.UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
		State: "VERIFIED", Digest: digests.source, SourceDigest: digests.source, ObservedDigest: digests.observed,
		VerifiedAt: stamp, ID: policy.ID, State_2: policy.State,
	}); err != nil {
		return err
	}
	return s.moveNetwork(ctx, res.ID, network.Provisioning, network.EvVerified)
}

// hostRoute is one IPv4 route from /proc/net/route. Device is the kernel
// interface that owns the route.
type hostRoute struct {
	Device   string
	Interval network.Interval
}

func hostRoutes() ([]network.Interval, error) {
	rows, err := hostRouteTable()
	if err != nil {
		return nil, err
	}
	out := make([]network.Interval, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Interval)
	}
	return out, nil
}

func hostRouteTable() ([]hostRoute, error) {
	body, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil, err
	}
	return parseHostRoutes(body)
}

func parseHostRoutes(body []byte) ([]hostRoute, error) {
	var out []hostRoute
	for i, line := range strings.Split(string(body), "\n") {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		dest, err := parseRouteHex(fields[1])
		if err != nil {
			return nil, err
		}
		mask, err := parseRouteHex(fields[7])
		if err != nil {
			return nil, err
		}
		if dest == 0 && mask == 0 {
			continue
		}
		start := dest & mask
		end := start | ^mask
		out = append(out, hostRoute{Device: fields[0], Interval: network.Interval{Start: start, End: end}})
	}
	return out, nil
}

func parseRouteHex(text string) (uint32, error) {
	n, err := strconv.ParseUint(text, 16, 32)
	if err != nil {
		return 0, err
	}
	var raw [4]byte
	binary.LittleEndian.PutUint32(raw[:], uint32(n))
	return binary.BigEndian.Uint32(raw[:]), nil
}
