package journal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
)

type stubSlices struct{ parent string }

func (s stubSlices) WorkloadParent(context.Context, string) (string, error) { return s.parent, nil }
func (s stubSlices) ControlParent() string                                  { return "platform-control.slice" }

func TestCreatePassesTheProjectSliceParent(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	fake := &fakeRuntime{}
	const parent = "platform-workload-0123456789abcdef0123456789abcdef.slice"
	loop := &Loop{
		DB: db, Runtime: fake,
		Now:    func() time.Time { return time.Unix(0, 0).UTC() },
		NewID:  func() string { return "id" },
		Policy: Policy{LauncherPath: "/aic-launcher"},
		Slices: stubSlices{parent: parent},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 1 || fake.last.CgroupParent != parent {
		t.Fatalf("creates %d parent %q", fake.creates, fake.last.CgroupParent)
	}
}

type stubCapacity struct{ reserves int }

func (s *stubCapacity) ReserveRuntime(context.Context, string, string, int64, int64, int64, int64, int64) error {
	s.reserves++
	return nil
}

func (s *stubCapacity) Advance(context.Context, string, int64, lifecycle.AllocEvent) error {
	return nil
}

func (s *stubCapacity) Admitted(context.Context, string, int64) (bool, error) { return true, nil }

func TestAfterAllocationCommitSkipsDockerCreate(t *testing.T) {
	t.Setenv("AIC_FAILPOINT", "after_allocation_commit")
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	fake := &fakeRuntime{}
	capacity := &stubCapacity{}
	loop := &Loop{
		DB: db, Runtime: fake, Capacity: capacity,
		Now:    func() time.Time { return time.Unix(0, 0).UTC() },
		NewID:  func() string { return "id" },
		Policy: Policy{LauncherPath: "/aic-launcher"},
	}
	err := loop.Pass(ctx)
	if !errors.Is(err, ErrCrashed) || fake.creates != 0 || capacity.reserves != 1 {
		t.Fatalf("err %v creates %d reserves %d", err, fake.creates, capacity.reserves)
	}
}

func TestAfterSliceEnsureSkipsDockerCreate(t *testing.T) {
	t.Setenv("AIC_FAILPOINT", "after_slice_ensure")
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	fake := &fakeRuntime{}
	loop := &Loop{
		DB: db, Runtime: fake,
		Now:    func() time.Time { return time.Unix(0, 0).UTC() },
		NewID:  func() string { return "id" },
		Policy: Policy{LauncherPath: "/aic-launcher"},
		Slices: stubSlices{parent: "platform-workload-0123456789abcdef0123456789abcdef.slice"},
	}
	err := loop.Pass(ctx)
	if !errors.Is(err, ErrCrashed) || fake.creates != 0 {
		t.Fatalf("err %v creates %d", err, fake.creates)
	}
}
