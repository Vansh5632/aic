package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

const reasonRouteConflict = "route_conflict"

func (s *networkService) hostRouteTable() ([]hostRoute, error) {
	if s.RouteTable != nil {
		return s.RouteTable()
	}
	return hostRouteTable()
}

// routeConflicts reports settled networks whose subnet overlaps a host route
// that is not the verified managed bridge's own connected route. The default
// route is already absent from the table. A missing table or a missing bridge
// identity is unknown, not a conflict. Drifted bridges stay on the existing
// drift path.
func (s *networkService) routeConflicts(live, drifted []liveNetwork) ([]liveNetwork, error) {
	moved := map[string]bool{}
	for _, item := range drifted {
		moved[item.res.ID] = true
	}
	var need []liveNetwork
	for _, item := range live {
		if item.settled() && !moved[item.res.ID] {
			need = append(need, item)
		}
	}
	if len(need) == 0 {
		return nil, nil
	}
	routes, err := s.hostRouteTable()
	if err != nil {
		return nil, err
	}
	var out []liveNetwork
	for _, item := range need {
		conflict, err := foreignRouteConflict(item, routes)
		if err != nil {
			return nil, err
		}
		if conflict {
			out = append(out, item)
		}
	}
	return out, nil
}

func foreignRouteConflict(item liveNetwork, routes []hostRoute) (bool, error) {
	if item.inst.BridgeName == "" || item.inst.Subnet == "" {
		return false, fmt.Errorf("network %s has no verified bridge identity", item.res.ID)
	}
	saved, err := network.ParseCIDR(item.inst.Subnet)
	if err != nil {
		return false, err
	}
	for _, route := range routes {
		if !network.Overlaps(saved, route.Interval) {
			continue
		}
		if route.Device == item.inst.BridgeName && route.Interval == saved {
			continue
		}
		return true, nil
	}
	return false, nil
}

// recoverRouteTable lists host routes for recover. RouteTable keeps the
// device so the managed bridge's own connected route is not a conflict.
// Recover tests that only stub Routes still supply intervals without a device.
func (s *networkService) recoverRouteTable() ([]hostRoute, error) {
	if s.RouteTable != nil {
		return s.RouteTable()
	}
	if s.Routes != nil {
		rows, err := s.Routes()
		if err != nil {
			return nil, err
		}
		out := make([]hostRoute, 0, len(rows))
		for _, row := range rows {
			out = append(out, hostRoute{Interval: row})
		}
		return out, nil
	}
	return hostRouteTable()
}

func (s *networkService) savedSubnetRouteConflict(prev sqlcgen.NetworkInstance) (bool, error) {
	routes, err := s.recoverRouteTable()
	if err != nil {
		return false, err
	}
	if prev.BridgeName == "" || prev.Subnet == "" {
		saved, err := network.ParseCIDR(prev.Subnet)
		if err != nil {
			return false, err
		}
		for _, route := range routes {
			if network.Overlaps(saved, route.Interval) {
				return true, nil
			}
		}
		return false, nil
	}
	return foreignRouteConflict(liveNetwork{inst: prev}, routes)
}

// noteRouteConflict degrades the affected network, quarantines it, and
// retires its exposure grants through the existing quarantine path.
// A conflict observed on an earlier generation is ignored.
func (s *networkService) noteRouteConflict(ctx context.Context, item liveNetwork) error {
	res, err := s.DB.Queries().GetNetworkResource(ctx, item.res.ID)
	if err != nil {
		return err
	}
	if res.Generation != item.res.Generation || res.Generation != item.inst.Generation {
		return nil
	}
	if res.State != string(network.Ready) && res.State != string(network.Degraded) {
		return nil
	}
	if err := s.releaseStaleRouteConflict(ctx, res.ID, res.Generation); err != nil {
		return err
	}
	if res.State == string(network.Ready) {
		if err := s.moveNetwork(ctx, res.ID, network.Ready, network.EvDegraded); err != nil {
			return err
		}
	}
	return s.noteQuarantine(ctx, res.ID, res.Generation, reasonRouteConflict)
}

// releaseStaleRouteConflict drops a route_conflict record that belongs to a
// retired generation. The current generation is recorded separately.
func (s *networkService) releaseStaleRouteConflict(ctx context.Context, resourceID string, generation int64) error {
	row, err := s.DB.Queries().GetActiveQuarantine(ctx, sqlcgen.GetActiveQuarantineParams{
		ResourceID: resourceID, Reason: reasonRouteConflict,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.Generation == generation {
		return nil
	}
	return s.syncQuarantine(ctx, map[string]bool{row.ID: true})
}
