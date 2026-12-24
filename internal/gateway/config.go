// Package gateway owns exposure records, the gateway control stream, and
// loopback listener reservation. It does not open Docker.
package gateway

import (
	"fmt"
	"time"
)

// Config is the required daemon configuration for exposure. A zero value is
// rejected. None of these fields is a compiled default.
type Config struct {
	PortMin         int
	PortMax         int
	ApprovedPorts   []int
	DrainDeadline   time.Duration
	SocketPath      string
	UID             uint32
	GID             uint32
	GatewayUnit     string
	CgroupPath      string
	ConnectTimeout  time.Duration
	IdleTimeout     time.Duration
	GrantLease      time.Duration
	BufferBytes     int
}

// Validate refuses a missing exposure configuration.
func (c Config) Validate() error {
	if c.PortMin <= 0 || c.PortMax <= 0 || c.PortMin > c.PortMax || c.PortMax > 65535 {
		return fmt.Errorf("exposure port pool is required")
	}
	if c.DrainDeadline <= 0 {
		return fmt.Errorf("exposure drain deadline is required")
	}
	if c.SocketPath == "" {
		return fmt.Errorf("gateway socket path is required")
	}
	if c.UID == 0 {
		return fmt.Errorf("gateway user id is required and must not be root")
	}
	if c.GID == 0 {
		return fmt.Errorf("gateway group id is required")
	}
	if c.ConnectTimeout <= 0 || c.IdleTimeout <= 0 || c.GrantLease <= 0 {
		return fmt.Errorf("gateway connect timeout, idle timeout, and grant lease are required")
	}
	if c.BufferBytes <= 0 {
		return fmt.Errorf("gateway buffer size is required")
	}
	for _, port := range c.ApprovedPorts {
		if port <= 0 || port > 65535 {
			return fmt.Errorf("approved port %d is invalid", port)
		}
	}
	return nil
}

func (c Config) allowsPort(port int) bool {
	if port >= c.PortMin && port <= c.PortMax {
		return true
	}
	for _, approved := range c.ApprovedPorts {
		if approved == port {
			return true
		}
	}
	return false
}
