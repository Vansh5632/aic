package admission

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestPressureSingleSampleDoesNotFlap(t *testing.T) {
	var gauge Hysteresis
	now := time.Unix(0, 0).UTC()
	if got := gauge.Observe(now, PressureCritical, 10*time.Second, 30*time.Second); got != PressureNormal {
		t.Fatalf("state %s", got)
	}
	if got := gauge.Observe(now.Add(time.Second), PressureCritical, 10*time.Second, 30*time.Second); got != PressureNormal {
		t.Fatalf("state %s", got)
	}
}

func TestPressureSustainInterval(t *testing.T) {
	var gauge Hysteresis
	now := time.Unix(0, 0).UTC()
	sustain := 10 * time.Second
	if gauge.Observe(now, PressurePressured, sustain, 30*time.Second) != PressureNormal {
		t.Fatal(gauge.State())
	}
	if gauge.Observe(now.Add(9*time.Second), PressurePressured, sustain, 30*time.Second) != PressureNormal {
		t.Fatal(gauge.State())
	}
	if gauge.Observe(now.Add(10*time.Second), PressurePressured, sustain, 30*time.Second) != PressurePressured {
		t.Fatal(gauge.State())
	}
}

func TestPressureRecoveryDuration(t *testing.T) {
	var gauge Hysteresis
	now := time.Unix(0, 0).UTC()
	sustain := 10 * time.Second
	recovery := 30 * time.Second
	gauge.Observe(now, PressureCritical, sustain, recovery)
	if gauge.Observe(now.Add(sustain), PressureCritical, sustain, recovery) != PressureCritical {
		t.Fatal(gauge.State())
	}
	recoveredAt := now.Add(sustain)
	if gauge.Observe(recoveredAt, PressureNormal, sustain, recovery) != PressureCritical {
		t.Fatal(gauge.State())
	}
	if gauge.Observe(recoveredAt.Add(recovery-time.Second), PressureNormal, sustain, recovery) != PressureCritical {
		t.Fatal(gauge.State())
	}
	if gauge.Observe(recoveredAt.Add(recovery), PressureNormal, sustain, recovery) != PressureNormal {
		t.Fatal(gauge.State())
	}
}

func TestPressuredStartWaitsAndCriticalBlocksJobs(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := insertOp(ctx, q, "op-a"); err != nil {
			return err
		}
		envID := "e"
		return svc.enqueue(ctx, q, QueueRuntime, "p", &envID, nil, "op-a", "start-e", Demand{CPU: 100, Memory: 100, Pids: 1})
	}); err != nil {
		t.Fatal(err)
	}
	svc.SetPressure(PressurePressured)
	if err := svc.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	class, err := svc.AdmissionClass(ctx, "e")
	if err != nil || class != ClassWaitingPressure {
		t.Fatalf("class %s err %v", class, err)
	}
	svc.SetPressure(PressureCritical)
	if _, err := svc.SubmitJob(ctx, "job", "e", nil, 0); !errors.Is(err, ErrRejected) {
		t.Fatalf("critical submit %v", err)
	}
}

func TestClassifyPressure(t *testing.T) {
	bounds := Thresholds{CPUHigh: 500000, CPULow: 200000, MemoryHigh: 200000, MemoryLow: 50000, IOHigh: 200000, IOLow: 50000}
	if ClassifyPressure(0, 0, 0, false, bounds) != PressureUnknown {
		t.Fatal("read failure")
	}
	if ClassifyPressure(500000, 0, 0, true, bounds) != PressureCritical {
		t.Fatal("critical")
	}
	if ClassifyPressure(200000, 0, 0, true, bounds) != PressurePressured {
		t.Fatal("pressured")
	}
	if ClassifyPressure(0, 0, 0, true, bounds) != PressureNormal {
		t.Fatal("normal")
	}
}
