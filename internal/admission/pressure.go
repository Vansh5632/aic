package admission

import "time"

// Thresholds are the operator PSI bounds, in millionths of 100 percent.
type Thresholds struct {
	CPUHigh, CPULow       int64
	MemoryHigh, MemoryLow int64
	IOHigh, IOLow         int64
}

// ClassifyPressure maps one sample to a level. It does not apply hysteresis.
func ClassifyPressure(cpu, memory, io int64, ok bool, bounds Thresholds) string {
	if !ok {
		return PressureUnknown
	}
	if cpu >= bounds.CPUHigh || memory >= bounds.MemoryHigh || io >= bounds.IOHigh {
		return PressureCritical
	}
	if cpu >= bounds.CPULow || memory >= bounds.MemoryLow || io >= bounds.IOLow {
		return PressurePressured
	}
	return PressureNormal
}

// Hysteresis holds the pressure state. One sample does not change it.
// A new level is adopted after the sustain interval. NORMAL is adopted
// after the recovery duration.
type Hysteresis struct {
	state   string
	pending string
	since   time.Time
}

// Observe returns the state after considering one sample at now.
func (h *Hysteresis) Observe(now time.Time, level string, sustain, recovery time.Duration) string {
	if h.state == "" {
		h.state = PressureNormal
		h.pending = level
		h.since = now
		return h.state
	}
	if level == h.state {
		h.pending = level
		h.since = now
		return h.state
	}
	if level != h.pending {
		h.pending = level
		h.since = now
		return h.state
	}
	wait := sustain
	if level == PressureNormal {
		wait = recovery
	}
	if !now.Before(h.since.Add(wait)) {
		h.state = level
	}
	return h.state
}

// State is the last adopted level.
func (h *Hysteresis) State() string {
	if h.state == "" {
		return PressureNormal
	}
	return h.state
}
