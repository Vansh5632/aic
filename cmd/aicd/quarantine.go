package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// noteQuarantine records one reason, blocks the network in the kernel, and
// retires its exposures.
func (s *networkService) noteQuarantine(ctx context.Context, resourceID string, generation int64, reason string) error {
	q := s.DB.Queries()
	row, err := q.GetActiveQuarantine(ctx, sqlcgen.GetActiveQuarantineParams{ResourceID: resourceID, Reason: reason})
	if errors.Is(err, sql.ErrNoRows) {
		row = sqlcgen.QuarantineRecord{ID: s.NewID(), State: string(network.QRequested)}
		err = q.InsertQuarantineRecord(ctx, sqlcgen.InsertQuarantineRecordParams{
			ID: row.ID, Scope: "NETWORK", ResourceID: resourceID, Generation: generation, Reason: reason,
			State: row.State, DetectedAt: s.stamp(),
		})
	}
	if err != nil {
		return err
	}
	if _, err := q.SetNetworkQuarantine(ctx, sqlcgen.SetNetworkQuarantineParams{Quarantined: 1, ID: resourceID}); err != nil {
		return err
	}
	// An enforced record is not installed again. Each install is an nftables
	// event, and the network watch inspects on every event.
	var blocked error
	if row.State != string(network.QEnforced) {
		blocked = s.syncQuarantine(ctx, nil)
	}
	if s.Exposures != nil {
		if err := s.Exposures.RetireNetwork(ctx, resourceID, "EMERGENCY", s.Now().Add(s.DrainDeadline)); err != nil {
			return errors.Join(blocked, err)
		}
	}
	return blocked
}

// syncQuarantine makes the kernel quarantine match the open records, without
// the ones in release. A record becomes ENFORCED or RELEASED only after the
// kernel listing shows it. When the narrow block cannot be confirmed, every
// managed network is blocked instead.
func (s *networkService) syncQuarantine(ctx context.Context, release map[string]bool) error {
	s.quarantineMu.Lock()
	defer s.quarantineMu.Unlock()
	rows, err := s.DB.Queries().ListOpenQuarantines(ctx)
	if err != nil {
		return err
	}
	var scope network.QuarantineScope
	var keep, drop []*sqlcgen.QuarantineRecord
	seen := map[string]bool{}
	for i := range rows {
		row := &rows[i]
		res, err := s.DB.Queries().GetNetworkResource(ctx, row.ResourceID)
		if err != nil {
			return err
		}
		// A deleted network's subnet can belong to a new network.
		if release[row.ID] || res.State == string(network.Deleted) {
			drop = append(drop, row)
			continue
		}
		keep = append(keep, row)
		if seen[res.ID] {
			continue
		}
		seen[res.ID] = true
		target, err := s.quarantineTarget(ctx, res)
		if err != nil {
			return err
		}
		scope.Targets = append(scope.Targets, target)
	}
	for _, row := range drop {
		if row.State == string(network.QEnforcing) {
			if err := s.moveQuarantine(ctx, row, network.EvQFailed); err != nil {
				return err
			}
		}
		if row.State != string(network.QRecovering) {
			if err := s.moveQuarantine(ctx, row, network.EvQRelease); err != nil {
				return err
			}
		}
	}
	for _, row := range keep {
		if row.State == string(network.QRequested) || row.State == string(network.QFailed) {
			if err := s.moveQuarantine(ctx, row, network.EvQApply); err != nil {
				return err
			}
		}
	}
	err = s.installQuarantine(scope)
	wide := false
	if err != nil {
		if wideErr := s.installQuarantine(network.QuarantineScope{All: true}); wideErr != nil {
			for _, row := range keep {
				if merr := s.moveQuarantine(ctx, row, network.EvQFailed); merr != nil {
					return merr
				}
			}
			return fmt.Errorf("quarantine was not confirmed in the kernel: %w", err)
		}
		wide = true
	}
	s.quarantineWide.Store(wide)
	for _, row := range keep {
		if row.State != string(network.QEnforced) {
			if err := s.moveQuarantine(ctx, row, network.EvQVerified); err != nil {
				return err
			}
		}
	}
	if wide {
		return fmt.Errorf("every managed network is blocked, because the narrow quarantine was not confirmed: %w", err)
	}
	if err := s.recordQuarantineDigest(ctx, scope); err != nil {
		return err
	}
	for _, row := range drop {
		if err := s.moveQuarantine(ctx, row, network.EvQReleaseVerified); err != nil {
			return err
		}
		open, err := s.DB.Queries().CountOpenQuarantine(ctx, row.ResourceID)
		if err != nil {
			return err
		}
		if open == 0 {
			if _, err := s.DB.Queries().SetNetworkQuarantine(ctx, sqlcgen.SetNetworkQuarantineParams{Quarantined: 0, ID: row.ResourceID}); err != nil {
				return err
			}
		}
	}
	return nil
}

// quarantineTarget names the bridge and, once a bridge was verified, its subnet.
func (s *networkService) quarantineTarget(ctx context.Context, res sqlcgen.NetworkResource) (network.QuarantineTarget, error) {
	inst, err := s.DB.Queries().GetNetworkInstance(ctx, sqlcgen.GetNetworkInstanceParams{NetworkID: res.ID, Generation: res.Generation})
	if err == nil && inst.BridgeName != "" {
		return network.QuarantineTarget{Bridge: inst.BridgeName, Subnet: inst.Subnet}, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return network.QuarantineTarget{}, err
	}
	// A recover bumps the generation before the new instance exists. The saved
	// bridge and subnet stay the quarantine target until that instance is recorded.
	if prev, perr := s.previousInstance(ctx, res); perr == nil && prev.BridgeName != "" {
		return network.QuarantineTarget{Bridge: prev.BridgeName, Subnet: prev.Subnet}, nil
	}
	bridge, err := network.BridgeName(s.BridgePrefix, res.ID)
	return network.QuarantineTarget{Bridge: bridge}, err
}

func (s *networkService) installQuarantine(scope network.QuarantineScope) error {
	if s.Quarantine == nil {
		return fmt.Errorf("firewall helper is required")
	}
	observed, err := s.Quarantine(scope)
	if err != nil {
		return err
	}
	rules, err := network.ParseNFTJSON(observed)
	if err != nil {
		return err
	}
	return network.QuarantineCovers(s.BridgePrefix, scope, rules)
}

func (s *networkService) moveQuarantine(ctx context.Context, row *sqlcgen.QuarantineRecord, event network.QuarantineEvent) error {
	next, ok := network.ApplyQuarantine(network.QuarantineState(row.State), event)
	if !ok {
		return fmt.Errorf("quarantine %s cannot %s from %s", row.ID, event, row.State)
	}
	if next == network.QEnforced {
		row.VerifiedAt = s.stamp()
	}
	if next == network.QReleased {
		row.ResolvedAt = s.stamp()
	}
	n, err := s.DB.Queries().UpdateQuarantineState(ctx, sqlcgen.UpdateQuarantineStateParams{
		State: string(next), VerifiedAt: row.VerifiedAt, ResolvedAt: row.ResolvedAt, ID: row.ID, State_2: row.State,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("quarantine %s left %s during the update", row.ID, row.State)
	}
	row.State = string(next)
	return nil
}

func (s *networkService) recordQuarantineDigest(ctx context.Context, scope network.QuarantineScope) error {
	digest, err := s.quarantineDigest(scope)
	if err != nil {
		return err
	}
	if s.BootID == "" {
		return nil
	}
	operational := ""
	if row, err := s.DB.Queries().GetFirewallVerification(ctx); err == nil {
		operational = row.OperationalDigest
	}
	if operational == "" {
		return nil
	}
	return s.DB.Queries().PutFirewallVerification(ctx, sqlcgen.PutFirewallVerificationParams{
		BootID: s.BootID, OperationalDigest: operational, QuarantineDigest: digest,
		VerifiedAt: s.stamp(),
	})
}

func (s *networkService) quarantineDigest(scope network.QuarantineScope) (string, error) {
	if scope.Empty() {
		return network.RulesDigest([]byte(`{"nftables":[]}`))
	}
	body, err := network.QuarantineGuard(s.QuarantineInet, s.QuarantineBridge, s.QuarantinePriority, s.BridgePrefix, scope)
	if err != nil {
		return "", err
	}
	listing, err := network.ListingFromText(body)
	if err != nil {
		return "", err
	}
	return network.RulesDigest(listing)
}

func (s *networkService) stamp() string { return s.Now().UTC().Format(time.RFC3339Nano) }
