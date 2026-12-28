package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/vansh5632/aic/internal/network"
)

const (
	reasonPolicyDrift    = "policy_drift"
	reasonInspectUnknown = "inspect_unknown"
)

// watchDrift inspects bridges and the live platform rulesets on its own period.
// nftables and Docker events start an early inspection. The reconcile loop does
// not own this clock.
func watchDrift(ctx context.Context, nets *networkService, dockerHints func(context.Context, func()), cfg network.DaemonConfig) {
	if cfg.Drift.Interval <= 0 {
		return
	}
	ticker := time.NewTicker(cfg.Drift.Interval)
	defer ticker.Stop()
	hints := make(chan struct{}, 1)
	note := func() {
		select {
		case hints <- struct{}{}:
		default:
		}
	}
	if dockerHints != nil {
		go dockerHints(ctx, note)
	}
	go commandHints(ctx, note, "nft", "monitor")
	go commandHints(ctx, note, "ip", "monitor", "route")
	for {
		select {
		case <-ctx.Done():
			return
		case <-hints:
			nets.inspectOnce(ctx)
		case <-ticker.C:
			nets.inspectOnce(ctx)
		}
	}
}

func (s *networkService) inspectOnce(ctx context.Context) {
	timeout := s.Drift.Timeout
	if timeout <= 0 {
		timeout = s.Timeout
	}
	check, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := s.inspectDriftPass(check); err != nil {
		log.Printf("drift inspection: %v", err)
	}
}

// inspectDriftPass checks Docker networks and the live operational and
// quarantine tables. No answer is unknown, not drift. New connected starts
// stop at once. Traffic is blocked when the stale limit has passed.
func (s *networkService) inspectDriftPass(ctx context.Context) error {
	live, drifted, ruleDrift, unknown, err := s.readDrift(ctx)
	if unknown {
		return s.noteUnknown(ctx, err)
	}
	if err != nil {
		return err
	}
	conflicts, err := s.routeConflicts(live, drifted)
	if err != nil {
		return s.noteUnknown(ctx, err)
	}

	s.inspectUnknown.Store(false)
	s.lastGood.Store(s.Now().UnixNano())
	if err := s.releaseUnknown(ctx); err != nil {
		return err
	}
	// noteQuarantine retires exposures, and that reapplies policy. The policy
	// lock is not held here, or that reapply would wait on this pass.
	for _, item := range drifted {
		if err := s.noteQuarantine(ctx, item.res.ID, item.res.Generation, "drift"); err != nil {
			return err
		}
	}
	for _, item := range conflicts {
		if err := s.noteRouteConflict(ctx, item); err != nil {
			return err
		}
	}
	if !ruleDrift {
		return nil
	}
	for _, item := range live {
		if item.settled() {
			if err := s.noteQuarantine(ctx, item.res.ID, item.res.Generation, reasonPolicyDrift); err != nil {
				return err
			}
		}
	}
	closed, err := s.DB.Closed(ctx)
	if err != nil {
		return err
	}
	if closed {
		return nil
	}
	return s.repairRules(ctx, live)
}

// readDrift inspects bridges and the live rulesets. The policy lock covers the
// read so a concurrent apply cannot look like drift. Quarantine and repair run
// after the lock is released. unknown means Docker or nftables did not answer.
func (s *networkService) readDrift(ctx context.Context) ([]liveNetwork, []liveNetwork, bool, bool, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()

	live, err := s.liveNetworks(ctx)
	if err != nil {
		return nil, nil, false, true, err
	}
	var drifted []liveNetwork
	for _, item := range live {
		if !item.settled() {
			continue
		}
		moved, err := s.bridgeDrifted(ctx, item)
		if err != nil {
			return nil, nil, false, true, errors.New("docker did not answer")
		}
		if moved {
			drifted = append(drifted, item)
		}
	}

	ruleDrift := false
	if len(live) > 0 {
		if s.Inspect == nil {
			return nil, nil, false, true, errors.New("firewall inspection is required")
		}
		observed, err := s.Inspect(s.Hooks.InetTable, s.Hooks.BridgeTable)
		if err != nil {
			return nil, nil, false, true, err
		}
		digest, err := network.RulesDigest(observed)
		if err != nil {
			ruleDrift = true
		} else if row, err := s.DB.Queries().GetFirewallVerification(ctx); err == nil {
			if row.BootID == s.BootID && row.OperationalDigest != "" && row.OperationalDigest != digest {
				ruleDrift = true
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, false, false, err
		}
		quarantine, err := s.Inspect(s.QuarantineInet, s.QuarantineBridge)
		if err != nil {
			return nil, nil, false, true, err
		}
		scope, err := s.openScope(ctx)
		if err != nil {
			return nil, nil, false, false, err
		}
		want, err := s.quarantineDigest(scope)
		if err != nil {
			return nil, nil, false, false, err
		}
		got, err := network.RulesDigest(quarantine)
		if err != nil || (!scope.Empty() && got != want) || (scope.Empty() && !emptyListing(quarantine) && got != want) {
			if err := s.syncQuarantineLocked(ctx); err != nil {
				log.Printf("quarantine reinstall: %v", err)
			}
		}
	}
	return live, drifted, ruleDrift, false, nil
}

func (s *networkService) repairRules(ctx context.Context, live []liveNetwork) error {
	digests, err := s.applyPolicy(ctx)
	if err != nil {
		return err
	}
	return s.releaseRuleFaults(ctx, live, digests)
}

func (s *networkService) noteUnknown(ctx context.Context, cause error) error {
	s.inspectUnknown.Store(true)
	last := s.lastGood.Load()
	if last == 0 {
		s.lastGood.Store(s.Now().UnixNano())
		return cause
	}
	if s.Now().UnixNano()-last < int64(s.Drift.Stale) {
		return cause
	}
	live, err := s.liveNetworks(ctx)
	if err != nil {
		return errors.Join(cause, err)
	}
	for _, item := range live {
		if item.settled() {
			if err := s.noteQuarantine(ctx, item.res.ID, item.res.Generation, reasonInspectUnknown); err != nil {
				return errors.Join(cause, err)
			}
		}
	}
	return cause
}

func (s *networkService) releaseUnknown(ctx context.Context) error {
	rows, err := s.DB.Queries().ListOpenQuarantines(ctx)
	if err != nil {
		return err
	}
	release := map[string]bool{}
	for _, row := range rows {
		if row.Reason == reasonInspectUnknown {
			release[row.ID] = true
		}
	}
	if len(release) == 0 {
		return nil
	}
	return s.syncQuarantine(ctx, release)
}

func (s *networkService) openScope(ctx context.Context) (network.QuarantineScope, error) {
	rows, err := s.DB.Queries().ListOpenQuarantines(ctx)
	if err != nil {
		return network.QuarantineScope{}, err
	}
	var scope network.QuarantineScope
	seen := map[string]bool{}
	for _, row := range rows {
		res, err := s.DB.Queries().GetNetworkResource(ctx, row.ResourceID)
		if err != nil {
			return scope, err
		}
		if res.State == string(network.Deleted) || seen[res.ID] {
			continue
		}
		seen[res.ID] = true
		target, err := s.quarantineTarget(ctx, res)
		if err != nil {
			return scope, err
		}
		scope.Targets = append(scope.Targets, target)
	}
	if s.quarantineWide.Load() {
		return network.QuarantineScope{All: true}, nil
	}
	return scope, nil
}

func emptyListing(raw []byte) bool {
	digest, err := network.RulesDigest(raw)
	if err != nil {
		return false
	}
	empty, err := network.RulesDigest([]byte(`{"nftables":[]}`))
	return err == nil && digest == empty
}

// syncQuarantineLocked reinstalls the open quarantine. The drift pass already
// holds policyMu; syncQuarantine takes only quarantineMu.
func (s *networkService) syncQuarantineLocked(ctx context.Context) error {
	return s.syncQuarantine(ctx, nil)
}
