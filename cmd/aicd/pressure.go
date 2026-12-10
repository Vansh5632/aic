package main

import (
	"context"
	"time"

	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/systemd"
)

func watchPressure(ctx context.Context, catalog *admission.Service, in admission.PolicyInput) {
	bounds := admission.Thresholds{
		CPUHigh: in.PSICpuHigh, CPULow: in.PSICpuLow,
		MemoryHigh: in.PSIMemoryHigh, MemoryLow: in.PSIMemoryLow,
		IOHigh: in.PSIIOHigh, IOLow: in.PSIIOLow,
	}
	var gauge admission.Hysteresis
	ticker := time.NewTicker(in.PSISample)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			sample, err := systemd.ReadPressure("/proc/pressure", systemd.CgroupRoot)
			level := admission.PressureUnknown
			if err == nil {
				level = admission.ClassifyPressure(sample.CPU, sample.Memory, sample.IO, sample.OK, bounds)
			}
			catalog.SetPressure(gauge.Observe(now, level, in.PSISustain, in.PSIRecovery))
		}
	}
}
