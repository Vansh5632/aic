package main

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// ruleFaults are the quarantine reasons caused by the platform's own rules. A
// verified rebuild releases them. The other reasons concern the bridge itself
// and stay until `aic network recover`.
var ruleFaults = map[string]bool{"policy_unverified": true, "boot_guard": true, "endpoint_unverified": true, "policy_drift": true}

// FirewallReady reports whether connected environments may start.
func (s *networkService) FirewallReady() bool {
	return s.firewallReady.Load() && !s.quarantineWide.Load() && !s.inspectUnknown.Load()
}

// StartFirewall rebuilds the host firewall from the database and removes the
// boot guard last. After a reboot the kernel has none of the platform's rules,
// although the database still calls them verified. Any failure keeps the guard
// and connected starts closed, and the caller tries again.
func (s *networkService) StartFirewall(ctx context.Context) error {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	s.firewallReady.Store(false)
	live, err := s.liveNetworks(ctx)
	if err != nil {
		return err
	}
	var drifted []liveNetwork
	stale := map[string]network.EndpointIdentity{}
	for _, item := range live {
		if !item.settled() {
			continue
		}
		moved, err := s.bridgeDrifted(ctx, item)
		if err != nil {
			return fmt.Errorf("inspect network %s: %w", item.res.ID, err)
		}
		if moved {
			drifted = append(drifted, item)
		}
	}
	for _, item := range live {
		if err := s.findStale(ctx, item, stale); err != nil {
			return fmt.Errorf("inspect the endpoints of network %s: %w", item.res.ID, err)
		}
	}
	s.stale.Store(&stale)
	for _, item := range drifted {
		if err := s.noteQuarantine(ctx, item.res.ID, item.res.Generation, "drift"); err != nil {
			return err
		}
	}
	conflicts, err := s.routeConflicts(live, drifted)
	if err != nil {
		return fmt.Errorf("inspect host routes: %w", err)
	}
	for _, item := range conflicts {
		if err := s.noteRouteConflict(ctx, item); err != nil {
			return err
		}
	}
	if err := s.syncQuarantine(ctx, nil); err != nil {
		return err
	}
	if err := journal.Hit("after_quarantine_install"); err != nil {
		return err
	}
	if len(live) > 0 {
		digests, err := s.applyPolicy(ctx)
		if err != nil {
			return err
		}
		if err := journal.Hit("after_startup_policy"); err != nil {
			return err
		}
		if err := s.releaseRuleFaults(ctx, live, digests); err != nil {
			return err
		}
	}
	s.firewallReady.Store(true)
	s.inspectUnknown.Store(false)
	s.lastGood.Store(s.Now().UnixNano())
	// With no managed network there is nothing to open. The guard stays until
	// the first network is verified.
	if len(live) > 0 {
		if err := s.openGuard(); err != nil {
			s.firewallReady.Store(false)
			return err
		}
	}
	return journal.Hit("after_guard_removed")
}

func (s *networkService) bridgeDrifted(ctx context.Context, item liveNetwork) (bool, error) {
	name := item.inst.DockerID
	if name == "" {
		name = item.inst.BridgeName
	}
	view, err := s.Bridges.InspectBridge(ctx, journal.BridgeSpec{
		Name: name, ProjectID: item.inst.ProjectID, ResourceID: item.inst.NetworkID, Subnet: item.inst.Subnet,
	})
	if err != nil {
		return false, err
	}
	return network.Drifted(network.BridgeView{
		DockerID: item.inst.DockerID, Subnet: item.inst.Subnet, ProjectID: item.inst.ProjectID,
		ResourceID: item.inst.NetworkID, Generation: strconv.FormatInt(item.inst.Generation, 10), Present: true,
	}, network.BridgeView{
		DockerID: view.ID, Subnet: view.Subnet, ProjectID: view.ProjectID,
		ResourceID: view.ResourceID, Generation: view.Generation, Present: view.Present,
	}), nil
}

// findStale adds the saved endpoints that no longer match a live container
// interface. After an aicd restart they all match. After a reboot none do.
func (s *networkService) findStale(ctx context.Context, item liveNetwork, stale map[string]network.EndpointIdentity) error {
	rows, err := s.DB.Queries().ListNetworkEndpoints(ctx, item.inst.NetworkID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		runtime, err := s.DB.Queries().GetRuntimeInstance(ctx, row.RuntimeID)
		if err != nil {
			return err
		}
		current := false
		if runtime.ContainerID != nil && *runtime.ContainerID != "" {
			if s.EndpointCurrent == nil {
				return fmt.Errorf("endpoint inspection is required")
			}
			current, err = s.EndpointCurrent(ctx, item.inst.DockerID, *runtime.ContainerID, journal.Endpoint{
				IP: row.Ipv4, MAC: row.Mac, Veth: row.VethName, IfIndex: int(row.VethIndex),
			})
			if err != nil {
				return err
			}
		}
		if !current {
			stale[row.ID] = endpointIdentity(item, row)
		}
	}
	return nil
}

func (s *networkService) staleEndpoints() map[string]network.EndpointIdentity {
	if found := s.stale.Load(); found != nil {
		return *found
	}
	return nil
}

// staleGrant reports a gateway grant that names an endpoint known to be gone.
func (s *networkService) staleGrant(grant network.GatewayGrant) bool {
	for _, ep := range s.staleEndpoints() {
		if ep.IP == grant.IP && ep.MAC == grant.MAC && ep.IfIndex == grant.IfIndex {
			return true
		}
	}
	return false
}

func (s *networkService) releaseRuleFaults(ctx context.Context, live []liveNetwork, digests policyDigests) error {
	q := s.DB.Queries()
	rows, err := q.ListOpenQuarantines(ctx)
	if err != nil {
		return err
	}
	ready := map[string]liveNetwork{}
	for _, item := range live {
		if item.settled() {
			ready[item.res.ID] = item
		}
	}
	release := map[string]bool{}
	for _, row := range rows {
		item, ok := ready[row.ResourceID]
		if !ok || !ruleFaults[row.Reason] {
			continue
		}
		policy, err := q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: item.res.ID, Generation: item.res.Generation})
		if err != nil {
			return err
		}
		if !verifiedPolicy(policy) {
			if _, err := q.UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
				State: "VERIFIED", Digest: digests.source, SourceDigest: digests.source, ObservedDigest: digests.observed,
				VerifiedAt: s.Now().UTC().Format(time.RFC3339Nano), ID: policy.ID, State_2: policy.State,
			}); err != nil {
				return err
			}
		}
		release[row.ID] = true
	}
	if len(release) == 0 {
		return nil
	}
	return s.syncQuarantine(ctx, release)
}

// checkGuard rebuilds the firewall when the boot guard came back under a
// running aicd, as it does when Docker restarts.
func (s *networkService) checkGuard(ctx context.Context) {
	if !s.firewallReady.Load() || s.GuardLoaded == nil {
		return
	}
	loaded, err := s.GuardLoaded()
	if err != nil || !loaded {
		return
	}
	live, err := s.liveNetworks(ctx)
	if err != nil {
		return
	}
	for _, item := range live {
		if item.settled() {
			log.Printf("the boot guard is loaded again; rebuilding the firewall")
			s.retryFirewall(ctx)
			return
		}
	}
}

func (s *networkService) retryFirewall(ctx context.Context) {
	if err := s.StartFirewall(ctx); err != nil {
		log.Printf("firewall is not ready, managed networks stay blocked: %v", err)
	}
}
