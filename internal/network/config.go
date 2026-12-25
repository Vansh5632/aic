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
}

// Validate rejects a configuration that would need a compiled default.
func (c DaemonConfig) Validate() (Interval, error) {
	if err := c.Probe.Validate(); err != nil {
		return Interval{}, err
	}
	if c.Reconcile <= 0 || c.RemoveTimeout <= 0 || c.Helper == "" || c.Dir == "" {
		return Interval{}, fmt.Errorf("reconcile period, remove timeout, firewall helper, and firewall directory are required")
	}
	if _, err := netip.ParseAddr(c.Resolver); err != nil {
		return Interval{}, fmt.Errorf("approved resolver: %w", err)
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
