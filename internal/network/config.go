package network

import (
	"fmt"
	"net/netip"
	"time"
)

// DaemonConfig is the operator configuration for M7. Missing fields are rejected.
type DaemonConfig struct {
	Pool               string
	Prefix             int
	BridgePrefix       string
	Probe              ProbeConfig
	Reconcile          time.Duration
	Resolver           string
	RemoveTimeout      time.Duration
	Helper             string
	Dir                string
	Hooks              Hooks
	BootInetTable      string
	BootBridgeTable    string
	BootPriority       string
	QuarantineInet     string
	QuarantineBridge   string
	QuarantinePriority string
	Drift              DriftConfig
}

// DriftConfig is the separate drift inspection. The values are required.
// They are not compiled defaults.
type DriftConfig struct {
	Interval time.Duration
	Timeout  time.Duration
	Stale    time.Duration
}

// Validate rejects settings that cannot meet the 10 second detection limit
// and the 15 second containment limit. A change is seen only after the next
// inspection finishes, and containment still has to install the quarantine.
func (c DriftConfig) Validate() error {
	if c.Interval <= 0 || c.Timeout <= 0 || c.Stale <= 0 {
		return fmt.Errorf("drift interval, drift timeout, and drift stale limit are required")
	}
	if c.Interval+c.Timeout > 10*time.Second {
		return fmt.Errorf("drift interval plus timeout must be at most 10 seconds")
	}
	if c.Interval+2*c.Timeout > 15*time.Second {
		return fmt.Errorf("drift interval plus two timeouts must be at most 15 seconds")
	}
	if c.Stale > 10*time.Second {
		return fmt.Errorf("drift stale limit must be at most 10 seconds")
	}
	if c.Stale < c.Timeout {
		return fmt.Errorf("drift stale limit must be at least the drift timeout")
	}
	return nil
}

// validApprovedResolver refuses an address that cannot be the only upstream.
// Private addresses stay allowed. Loopback, unspecified, and multicast do not.
func validApprovedResolver(text string) error {
	addr, err := netip.ParseAddr(text)
	if err != nil {
		return fmt.Errorf("approved resolver: %w", err)
	}
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() {
		return fmt.Errorf("approved resolver %s is loopback, unspecified, or multicast", text)
	}
	return nil
}

// Validate rejects a configuration that would need a compiled default.
func (c DaemonConfig) Validate() (Interval, error) {
	if err := c.Probe.Validate(); err != nil {
		return Interval{}, err
	}
	if err := c.Drift.Validate(); err != nil {
		return Interval{}, err
	}
	if c.Reconcile <= 0 || c.RemoveTimeout <= 0 || c.Helper == "" || c.Dir == "" {
		return Interval{}, fmt.Errorf("reconcile period, remove timeout, firewall helper, and firewall directory are required")
	}
	if err := validApprovedResolver(c.Resolver); err != nil {
		return Interval{}, err
	}
	if err := ValidBridgePrefix(c.BridgePrefix); err != nil {
		return Interval{}, err
	}
	pool, err := ParseCIDR(c.Pool)
	if err != nil {
		return Interval{}, err
	}
	chosen, err := FirstFit(pool, c.Prefix, nil)
	if err != nil {
		return Interval{}, err
	}
	cidr, err := chosen.Format()
	if err != nil {
		return Interval{}, err
	}
	gateway, err := Gateway(cidr)
	if err != nil {
		return Interval{}, err
	}
	snap := PolicySnapshot{
		Hooks: c.Hooks, BridgePrefix: c.BridgePrefix, Resolver: c.Resolver,
		Managed:     []ManagedNet{{Prefix: cidr, Gateway: gateway, Profile: "INTERNAL"}},
		Protected:   SpecialUse(),
		Untouchable: []string{c.BootInetTable, c.BootBridgeTable, c.QuarantineInet, c.QuarantineBridge},
	}
	if _, _, err := Compile(snap); err != nil {
		return Interval{}, err
	}
	if _, err := BootGuard(c.BootInetTable, c.BootBridgeTable, c.BootPriority, c.BridgePrefix); err != nil {
		return Interval{}, err
	}
	if _, err := QuarantineGuard(c.QuarantineInet, c.QuarantineBridge, c.QuarantinePriority, c.BridgePrefix, QuarantineScope{All: true}); err != nil {
		return Interval{}, err
	}
	return pool, nil
}
