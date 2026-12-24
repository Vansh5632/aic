package gateway

import (
	"fmt"
	"sort"
)

// ChoosePort picks the first free port in the pool, then an approved port.
// occupied is the set of ports that already have a live reservation.
func ChoosePort(cfg Config, requested int, occupied map[int]bool) (int, error) {
	if err := cfg.Validate(); err != nil {
		return 0, err
	}
	if requested > 0 {
		if !cfg.allowsPort(requested) {
			return 0, fmt.Errorf("host port %d is outside the pool and the approved ports", requested)
		}
		if occupied[requested] {
			return 0, fmt.Errorf("host port %d is reserved", requested)
		}
		return requested, nil
	}
	for port := cfg.PortMin; port <= cfg.PortMax; port++ {
		if !occupied[port] {
			return port, nil
		}
	}
	approved := append([]int(nil), cfg.ApprovedPorts...)
	sort.Ints(approved)
	for _, port := range approved {
		if !occupied[port] {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no exposure port is free")
}

func occupiedSet(ports []int64) map[int]bool {
	out := make(map[int]bool, len(ports))
	for _, port := range ports {
		out[int(port)] = true
	}
	return out
}
