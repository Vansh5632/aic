package network

import "time"

// BridgeView is one inspected bridge.
type BridgeView struct {
	DockerID   string
	Subnet     string
	ProjectID  string
	ResourceID string
	Generation string
	Present    bool
}

// Drifted reports whether the inspection disagrees with the desired bridge.
// A missing bridge is drift. Quarantine is the caller's protective condition.
func Drifted(desired, observed BridgeView) bool {
	if !observed.Present || desired.DockerID == "" {
		return true
	}
	return desired.DockerID != observed.DockerID || desired.Subnet != observed.Subnet ||
		desired.ProjectID != observed.ProjectID || desired.ResourceID != observed.ResourceID ||
		desired.Generation != observed.Generation
}

// Due reports whether an inspection should run. A hint runs now. With no
// hint, the operator period is the fallback.
func Due(last, now time.Time, period time.Duration, hinted bool) bool {
	if period <= 0 {
		return false
	}
	if hinted {
		return true
	}
	if last.IsZero() {
		return true
	}
	return !now.Before(last.Add(period))
}
