package broker

import (
	"context"
	"fmt"
	"time"
)

// NetworkDouble is a test stand-in for bridge create, inspect, and remove.
// It can report an unknown outcome, a conflict, and a refusal to repeat an
// ambiguous change. A success-only fake is not a valid substitute.
type NetworkDouble struct {
	Mode      string
	bridges   map[string]NetworkView
	ambiguous map[string]bool
}

// CreateNetwork implements the three non-success outcomes and a recorded create.
func (d *NetworkDouble) CreateNetwork(_ context.Context, spec NetworkSpec) (string, error) {
	if d.bridges == nil {
		d.bridges = map[string]NetworkView{}
		d.ambiguous = map[string]bool{}
	}
	switch d.Mode {
	case "conflict":
		return "", ErrNetworkConflict
	case "refuse":
		if d.ambiguous[spec.Name] {
			return "", ErrRefuseRepeat
		}
	case "unknown":
		d.bridges[spec.Name] = NetworkView{ID: "unknown-" + spec.Name, Name: spec.Name, Subnet: spec.Subnet, Present: true}
		d.ambiguous[spec.Name] = true
		return "", ErrUnknown
	}
	if _, ok := d.bridges[spec.Name]; ok {
		return "", ErrNetworkConflict
	}
	id := "id-" + spec.Name
	d.bridges[spec.Name] = NetworkView{
		ID: id, Name: spec.Name, Subnet: spec.Subnet, ProjectID: spec.ProjectID,
		ResourceID: spec.ResourceID, Generation: spec.Generation, Present: true,
	}
	if d.Mode == "refuse" {
		d.ambiguous[spec.Name] = true
	}
	return id, nil
}

// ListNetworkIPAM reports recorded IPv4 subnets, or unknown when that was the create outcome.
func (d *NetworkDouble) ListNetworkIPAM(_ context.Context) ([]NetworkIPAM, error) {
	if d.Mode == "unknown" {
		return nil, ErrUnknown
	}
	var out []NetworkIPAM
	for _, view := range d.bridges {
		if view.Subnet == "" {
			continue
		}
		out = append(out, NetworkIPAM{ID: view.ID, Name: view.Name, Subnet: view.Subnet})
	}
	return out, nil
}

// InspectNetwork reports the recorded bridge, or unknown when that was the create outcome.
func (d *NetworkDouble) InspectNetwork(_ context.Context, id string) (NetworkView, error) {
	for _, view := range d.bridges {
		if view.ID == id || view.Name == id {
			if d.Mode == "unknown" {
				return NetworkView{}, ErrUnknown
			}
			return view, nil
		}
	}
	return NetworkView{}, nil
}

// RemoveNetwork deletes a recorded bridge, or refuses to repeat an ambiguous remove.
func (d *NetworkDouble) RemoveNetwork(_ context.Context, id string, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("network removal timeout is required")
	}
	if d.Mode == "refuse" && d.ambiguous["remove:"+id] {
		return ErrRefuseRepeat
	}
	if d.Mode == "unknown" {
		d.ambiguous["remove:"+id] = true
		return ErrUnknown
	}
	for name, view := range d.bridges {
		if view.ID == id || view.Name == id {
			delete(d.bridges, name)
			return nil
		}
	}
	return nil
}
