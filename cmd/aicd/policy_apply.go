package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

var (
	errNoLiveNetwork = errors.New("no live network is available for a policy reapply")
	// errPolicyUncovered means the helper loaded a ruleset and the kernel
	// listing does not hold what was compiled.
	errPolicyUncovered = errors.New("observed policy does not cover the managed networks")
)

// liveNetwork is a network that is not deleted, with its current bridge.
type liveNetwork struct {
	res  sqlcgen.NetworkResource
	inst sqlcgen.NetworkInstance
}

// settled reports a network whose bridge must exist. A bridge that is being
// created, recovered, or deleted may be missing without being drift.
func (n liveNetwork) settled() bool {
	return n.res.State == string(network.Ready) || n.res.State == string(network.Degraded)
}

func (s *networkService) liveNetworks(ctx context.Context) ([]liveNetwork, error) {
	instances, err := s.DB.Queries().ListNetworkInstances(ctx)
	if err != nil {
		return nil, err
	}
	var out []liveNetwork
	for _, inst := range instances {
		res, err := s.DB.Queries().GetNetworkResource(ctx, inst.NetworkID)
		if err != nil {
			return nil, err
		}
		if res.State == string(network.Deleted) || inst.Generation != res.Generation {
			continue
		}
		out = append(out, liveNetwork{res: res, inst: inst})
	}
	return out, nil
}

// endpointsOf lists the attached endpoints of one network. An endpoint that the
// startup step could not match to a live interface is left out, so its saved
// interface index never becomes an accept.
func (s *networkService) endpointsOf(ctx context.Context, live liveNetwork) ([]network.EndpointIdentity, error) {
	rows, err := s.DB.Queries().ListNetworkEndpoints(ctx, live.inst.NetworkID)
	if err != nil {
		return nil, err
	}
	stale := s.staleEndpoints()
	var out []network.EndpointIdentity
	for _, row := range rows {
		if _, ok := stale[row.ID]; ok {
			continue
		}
		out = append(out, endpointIdentity(live, row))
	}
	return out, nil
}

func endpointIdentity(live liveNetwork, row sqlcgen.NetworkAttachment) network.EndpointIdentity {
	return network.EndpointIdentity{
		IfIndex: int(row.VethIndex), MAC: row.Mac, IP: row.Ipv4,
		Bridge: live.inst.BridgeName, Profile: live.res.Profile, Role: row.Role,
	}
}

// policyDigests identify one applied ruleset. Observed is the digest of the
// error text when the helper failed.
type policyDigests struct {
	source, observed string
}

// applyPolicy is the only path that loads the operational ruleset. The lock
// covers the database read and the load, so an older snapshot cannot replace a
// newer one.
func (s *networkService) applyPolicy(ctx context.Context) (policyDigests, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	return s.applyPolicyLocked(ctx)
}

func (s *networkService) applyPolicyLocked(ctx context.Context) (policyDigests, error) {
	var out policyDigests
	if s.Apply == nil {
		return out, fmt.Errorf("firewall helper is required")
	}
	live, err := s.liveNetworks(ctx)
	if err != nil {
		return out, err
	}
	if len(live) == 0 {
		return out, errNoLiveNetwork
	}
	first := live[0]
	endpoints, err := s.endpointsOf(ctx, first)
	if err != nil {
		return out, err
	}
	snap, err := s.snapshot(ctx, first.res.Profile, first.inst.Subnet, first.inst.BridgeName, endpoints)
	if err != nil {
		return out, err
	}
	body, _, err := network.Compile(snap)
	if err != nil {
		return out, err
	}
	out.source = digestHex([]byte(body))
	observed, err := s.Apply(body)
	if err != nil {
		out.observed = digestHex([]byte(err.Error()))
		return out, fmt.Errorf("policy was not verified: %w", err)
	}
	out.observed = digestHex(observed)
	parsed, err := network.ParseNFTJSON(observed)
	if err != nil {
		return out, fmt.Errorf("%w: %w", errPolicyUncovered, err)
	}
	if err := network.RulesCover(snap, parsed); err != nil {
		return out, fmt.Errorf("%w: %w", errPolicyUncovered, err)
	}
	if err := network.ListingExact(body, observed); err != nil {
		return out, fmt.Errorf("%w: %w", errPolicyUncovered, err)
	}
	digest, err := network.RulesDigest(observed)
	if err != nil {
		return out, fmt.Errorf("%w: %w", errPolicyUncovered, err)
	}
	out.observed = digest
	if err := s.storeFirewall(ctx, digest, ""); err != nil {
		return out, err
	}
	return out, nil
}

// storeFirewall records the last verified ruleset. An empty quarantine digest
// keeps the one already stored.
func (s *networkService) storeFirewall(ctx context.Context, operational, quarantine string) error {
	if s.DB == nil || s.BootID == "" {
		return nil
	}
	if quarantine == "" {
		row, err := s.DB.Queries().GetFirewallVerification(ctx)
		if err == nil {
			quarantine = row.QuarantineDigest
		}
	}
	if quarantine == "" {
		empty, err := network.RulesDigest([]byte(`{"nftables":[]}`))
		if err != nil {
			return err
		}
		quarantine = empty
	}
	if operational == "" {
		return nil
	}
	return s.DB.Queries().PutFirewallVerification(ctx, sqlcgen.PutFirewallVerificationParams{
		BootID: s.BootID, OperationalDigest: operational, QuarantineDigest: quarantine,
		VerifiedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
}

// ReapplyPolicy compiles every live network plus the current gateway grants,
// applies the ruleset, and verifies the observed kernel policy.
func (s *networkService) ReapplyPolicy(ctx context.Context) error {
	_, err := s.applyPolicy(ctx)
	return err
}

// openGuard removes the boot guard. Until the startup step has succeeded the
// guard stays, whatever one network's own policy says.
func (s *networkService) openGuard() error {
	if s.RetireBoot == nil {
		return fmt.Errorf("boot guard was not retired")
	}
	if !s.firewallReady.Load() {
		return nil
	}
	return s.RetireBoot()
}
