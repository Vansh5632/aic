package main

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
)

// externalConflicts reads host IPv4 networks, host addresses, Docker IPAM,
// and the live control-network range. It does not open a database transaction.
// The default route is dropped. A missing observation is an error.
func (s *networkService) externalConflicts(ctx context.Context) ([]network.Interval, error) {
	routes, err := s.allocationRoutes()
	if err != nil {
		return nil, fmt.Errorf("inspect host routes: %w", err)
	}
	return s.conflictsWithRoutes(ctx, routes)
}

func (s *networkService) conflictsWithRoutes(ctx context.Context, routes []network.Interval) ([]network.Interval, error) {
	if s.DockerIPAM == nil {
		return nil, fmt.Errorf("docker IPAM inspection is required: %w", admission.ErrRejected)
	}
	used := append([]network.Interval(nil), routes...)
	addrs, err := s.hostAddresses()
	if err != nil {
		return nil, fmt.Errorf("inspect host addresses: %w", err)
	}
	used = append(used, addrs...)
	ipam, err := s.DockerIPAM(ctx)
	if err != nil {
		return nil, fmt.Errorf("inspect docker IPAM: %w", err)
	}
	used = append(used, ipam...)
	if s.ControlNet != nil {
		control, err := s.ControlNet(ctx)
		if err != nil {
			return nil, fmt.Errorf("inspect control network: %w", err)
		}
		used = append(used, control...)
	}
	return network.Conflicts(used), nil
}

// overlapBridges applies the FR-71 overlap check to every Docker create.
// Inspect and remove stay on the inner broker surface.
type overlapBridges struct {
	inner journal.Bridges
	svc   *networkService
}

func (s *networkService) guardCreates() {
	if s == nil || s.Bridges == nil {
		return
	}
	if _, ok := s.Bridges.(overlapBridges); ok {
		return
	}
	s.Bridges = overlapBridges{inner: s.Bridges, svc: s}
}

func (b overlapBridges) CreateBridge(ctx context.Context, spec journal.BridgeSpec) (string, error) {
	if err := b.svc.reverifyBeforeCreate(ctx, spec); err != nil {
		return "", err
	}
	return b.inner.CreateBridge(ctx, spec)
}

func (b overlapBridges) InspectBridge(ctx context.Context, spec journal.BridgeSpec) (journal.BridgeView, error) {
	return b.inner.InspectBridge(ctx, spec)
}

func (b overlapBridges) RemoveBridge(ctx context.Context, name string, timeout time.Duration) error {
	return b.inner.RemoveBridge(ctx, name, timeout)
}

func (s *networkService) allocationRoutes() ([]network.Interval, error) {
	if s.RouteTable != nil {
		rows, err := s.RouteTable()
		if err != nil {
			return nil, err
		}
		out := make([]network.Interval, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.Interval)
		}
		return out, nil
	}
	if s.Routes != nil {
		return s.Routes()
	}
	return hostRoutes()
}

func (s *networkService) hostAddresses() ([]network.Interval, error) {
	if s.HostAddrs != nil {
		return s.HostAddrs()
	}
	return hostIPv4Networks()
}

func hostIPv4Networks() ([]network.Interval, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []network.Interval
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			return nil, err
		}
		more, err := intervalsFromAddrs(addrs)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

func intervalsFromAddrs(addrs []net.Addr) ([]network.Interval, error) {
	var out []network.Interval
	for _, addr := range addrs {
		ipnet, ok := addr.(*net.IPNet)
		if !ok || ipnet.IP.To4() == nil {
			continue
		}
		ones, bits := ipnet.Mask.Size()
		if bits != 32 {
			return nil, fmt.Errorf("host address %s has no IPv4 prefix", ipnet.IP)
		}
		iv, err := network.ParseCIDR(fmt.Sprintf("%s/%d", ipnet.IP.To4().String(), ones))
		if err != nil {
			return nil, err
		}
		out = append(out, iv)
	}
	return out, nil
}

func overlapsAny(candidate network.Interval, used []network.Interval) bool {
	for _, item := range used {
		if network.Overlaps(candidate, item) {
			return true
		}
	}
	return false
}

// reverifyBeforeCreate repeats the overlap check immediately before Docker
// create. An inspection that cannot say refuses the create. A present
// candidate with the same identity keeps the existing create and recovery
// path. Any other observation still has to pass the overlap check.
func (s *networkService) reverifyBeforeCreate(ctx context.Context, spec journal.BridgeSpec) error {
	view, err := s.Bridges.InspectBridge(ctx, spec)
	if err != nil {
		return err
	}
	if sameBridgeIdentity(view, spec) {
		return nil
	}
	chosen, err := network.ParseCIDR(spec.Subnet)
	if err != nil {
		return err
	}
	routes, err := s.preCreateRoutes(spec, chosen)
	if err != nil {
		return fmt.Errorf("inspect host routes: %w", err)
	}
	external, err := s.conflictsWithRoutes(ctx, routes)
	if err != nil {
		return err
	}
	used := append([]network.Interval{}, s.Extra...)
	used = append(used, external...)
	occupied, err := s.DB.Queries().ListOccupiedSubnets(ctx)
	if err != nil {
		return err
	}
	for _, row := range occupied {
		if row.NetworkID == spec.ResourceID {
			continue
		}
		used = append(used, network.Interval{Start: uint32(row.StartAddr), End: uint32(row.EndAddr)})
	}
	if overlapsAny(chosen, network.Conflicts(used)) {
		return fmt.Errorf("subnet %s overlaps a host, Docker, or reserved range: %w", spec.Subnet, admission.ErrRejected)
	}
	return nil
}

func sameBridgeIdentity(view journal.BridgeView, spec journal.BridgeSpec) bool {
	return view.Present && !view.Duplicate && view.ID != "" &&
		view.Subnet == spec.Subnet && view.ProjectID == spec.ProjectID &&
		view.ResourceID == spec.ResourceID && view.Generation == spec.Generation
}

// The managed bridge's own connected route is not a foreign conflict.
func (s *networkService) preCreateRoutes(spec journal.BridgeSpec, chosen network.Interval) ([]network.Interval, error) {
	if s.RouteTable != nil {
		rows, err := s.RouteTable()
		if err != nil {
			return nil, err
		}
		out := make([]network.Interval, 0, len(rows))
		for _, row := range rows {
			if spec.Bridge != "" && row.Device == spec.Bridge && row.Interval == chosen {
				continue
			}
			out = append(out, row.Interval)
		}
		return out, nil
	}
	return s.allocationRoutes()
}
