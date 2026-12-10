package systemd

import (
	"context"
	"errors"
	"testing"

	sd "github.com/coreos/go-systemd/v22/dbus"
)

func TestProjectSliceRejectsADisplayName(t *testing.T) {
	if _, err := ProjectSlice("demo"); err == nil {
		t.Fatal("display name accepted")
	}
	id := "0123456789abcdef0123456789abcdef"
	name, err := ProjectSlice(id)
	if err != nil || name != "platform-workload-"+id+".slice" {
		t.Fatalf("name %q err %v", name, err)
	}
}

func TestEnsureSliceReadsBackTheRequestedProperties(t *testing.T) {
	fake := newFakeUnits()
	client := &Client{api: fake}
	spec := Slice{Parent: WorkloadSlice, Limits: Limits{
		CPUMillis: 1500, MemoryBytes: 4096, SwapBytes: 0, Pids: 32, CPUWeight: 100,
	}}
	if err := client.EnsureSlice(context.Background(), "platform-workload-0123456789abcdef0123456789abcdef.slice", spec); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 1 || fake.sets != 0 {
		t.Fatalf("starts %d sets %d", fake.starts, fake.sets)
	}
}

func TestEnsureSliceUpdatesAnExistingUnit(t *testing.T) {
	fake := newFakeUnits()
	name := ControlSlice
	fake.units[name] = map[string]interface{}{
		"MemoryMax": uint64(1), "MemorySwapMax": uint64(0), "MemoryLow": uint64(1),
		"TasksMax": uint64(1), "CPUQuotaPerSecUSec": uint64(1), "CPUWeight": uint64(1),
		"Slice": PlatformSlice, "DefaultDependencies": false,
	}
	client := &Client{api: fake}
	spec := Slice{Parent: PlatformSlice, Limits: Limits{
		CPUMillis: 500, MemoryBytes: 2048, SwapBytes: 0, Pids: 16, MemoryLow: 512, CPUWeight: 100,
	}}
	if err := client.EnsureSlice(context.Background(), name, spec); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 0 || fake.sets != 1 {
		t.Fatalf("starts %d sets %d", fake.starts, fake.sets)
	}
}

func TestAsUintReadsSystemdDuration(t *testing.T) {
	got, ok := asUint("2s")
	if !ok || got != 2000000 {
		t.Fatalf("got %d ok %v", got, ok)
	}
}

func TestEnsureSliceReplacesAUnitThatWillNotTakeLimits(t *testing.T) {
	fake := newFakeUnits()
	fake.units[PlatformSlice] = map[string]interface{}{}
	fake.setErr = errors.New("cannot set property")
	client := &Client{api: fake}
	if err := client.EnsureSlice(context.Background(), PlatformSlice, Slice{Limits: sampleLimits()}); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 1 {
		t.Fatalf("starts %d", fake.starts)
	}
	if err := matchSlice(Slice{Limits: sampleLimits()}, fake.units[PlatformSlice]); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureSliceLeavesDefaultDependenciesOnAnExistingUnit(t *testing.T) {
	fake := newFakeUnits()
	limits := sampleLimits()
	fake.units[PlatformSlice] = map[string]interface{}{
		"MemoryMax": limits.MemoryBytes, "MemorySwapMax": uint64(0), "TasksMax": limits.Pids,
		"CPUQuotaPerSecUSec": limits.CPUMillis * 1000, "CPUWeight": limits.CPUWeight,
		"DefaultDependencies": true,
	}
	client := &Client{api: fake}
	if err := client.EnsureSlice(context.Background(), PlatformSlice, Slice{Limits: limits}); err != nil {
		t.Fatal(err)
	}
	if fake.sets != 0 {
		t.Fatal("existing DefaultDependencies was sent to SetUnitProperties")
	}
}

func TestEnsureSliceStartFailureLeavesTheUnitAbsent(t *testing.T) {
	fake := newFakeUnits()
	fake.startErr = errors.New("permission denied")
	client := &Client{api: fake}
	err := client.EnsureSlice(context.Background(), WorkloadSlice, Slice{Parent: PlatformSlice, Limits: sampleLimits()})
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("err %v", err)
	}
}

func TestEnsureSliceAmbiguousJobIsNotSuccess(t *testing.T) {
	fake := newFakeUnits()
	fake.job = "timeout"
	client := &Client{api: fake}
	err := client.EnsureSlice(context.Background(), WorkloadSlice, Slice{Parent: PlatformSlice, Limits: sampleLimits()})
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("err %v", err)
	}
}

func TestEnsureSliceMissingJobResultIsAmbiguous(t *testing.T) {
	fake := newFakeUnits()
	fake.job = "missing"
	client := &Client{api: fake}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := client.EnsureSlice(ctx, WorkloadSlice, Slice{Parent: PlatformSlice, Limits: sampleLimits()})
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("err %v", err)
	}
}

func TestPoolsRejectWorkloadSwapAndAMissingMemoryLow(t *testing.T) {
	pools := samplePools()
	pools.Workload.SwapBytes = 1
	if err := pools.Validate(); err == nil {
		t.Fatal("swap accepted")
	}
	pools = samplePools()
	pools.Control.MemoryLow = 0
	if err := pools.Validate(); err == nil {
		t.Fatal("missing memory.low accepted")
	}
	pools = samplePools()
	if err := pools.Fits(pools.HeadroomMemory+pools.Control.MemoryBytes+pools.Workload.MemoryBytes-1, 10000); err == nil {
		t.Fatal("oversize memory accepted")
	}
}

func sampleLimits() Limits {
	return Limits{CPUMillis: 100, MemoryBytes: 1024, Pids: 8, CPUWeight: 100}
}

func samplePools() Pools {
	return Pools{
		HeadroomMemory: 1024,
		Control:        Limits{CPUMillis: 100, MemoryBytes: 2048, Pids: 8, MemoryLow: 512, CPUWeight: 100},
		Workload:       Limits{CPUMillis: 200, MemoryBytes: 4096, Pids: 16, CPUWeight: 100},
		OvercommitNum:  1,
		OvercommitDen:  1,
	}
}

type fakeUnits struct {
	units    map[string]map[string]interface{}
	startErr error
	setErr   error
	job      string
	starts   int
	sets     int
}

func newFakeUnits() *fakeUnits {
	return &fakeUnits{units: map[string]map[string]interface{}{}}
}

func (f *fakeUnits) StartTransientUnitContext(_ context.Context, name string, _ string, properties []sd.Property, ch chan<- string) (int, error) {
	f.starts++
	if f.startErr != nil {
		return 0, f.startErr
	}
	f.units[name] = decodeProps(properties)
	if f.job == "missing" {
		return 1, nil
	}
	result := f.job
	if result == "" {
		result = "done"
	}
	ch <- result
	return 1, nil
}

func (f *fakeUnits) SetUnitPropertiesContext(_ context.Context, name string, _ bool, properties ...sd.Property) error {
	f.sets++
	if f.setErr != nil {
		return f.setErr
	}
	cur := f.units[name]
	if cur == nil {
		cur = map[string]interface{}{}
		f.units[name] = cur
	}
	for name, value := range decodeProps(properties) {
		cur[name] = value
	}
	return nil
}

func (f *fakeUnits) GetUnitPropertiesContext(_ context.Context, unit string) (map[string]interface{}, error) {
	props, ok := f.units[unit]
	if !ok {
		return nil, ErrUnitNotFound
	}
	return props, nil
}

func decodeProps(properties []sd.Property) map[string]interface{} {
	out := map[string]interface{}{}
	for _, prop := range properties {
		out[prop.Name] = prop.Value.Value()
	}
	return out
}
