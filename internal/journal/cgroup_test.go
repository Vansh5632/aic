package journal

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestVG07MatchCgroup(t *testing.T) {
	parent := "platform-workload-p.slice"
	ok := CgroupView{
		MemoryMax: 1024, CPUMillis: 100, PidsMax: 16, SwapMax: 0, SubtreeOK: true,
		Controllers: map[string]bool{"cpu": true, "memory": true, "pids": true},
		Ancestors:   []string{parent},
	}
	if MatchCgroup(ok, parent, 100, 1024, 16, 0) != "" {
		t.Fatal("expected a match")
	}
	wrong := ok
	wrong.Ancestors = []string{"other.slice"}
	if MatchCgroup(wrong, parent, 100, 1024, 16, 0) != "wrong parent" {
		t.Fatal(MatchCgroup(wrong, parent, 100, 1024, 16, 0))
	}
	missing := ok
	missing.Controllers = map[string]bool{"cpu": true}
	if MatchCgroup(missing, parent, 100, 1024, 16, 0) != "missing controller" {
		t.Fatal(MatchCgroup(missing, parent, 100, 1024, 16, 0))
	}
	mismatch := ok
	mismatch.MemoryMax = 1
	if MatchCgroup(mismatch, parent, 100, 1024, 16, 0) != "mismatched limit" {
		t.Fatal(MatchCgroup(mismatch, parent, 100, 1024, 16, 0))
	}
}

func TestVG07PassingVerdictActivates(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	parent := "platform-workload-p.slice"
	capacity := &recordingCapacity{db: db}
	loop := cgroupLoop(db, capacity, parent, passingView(parent), &fakeRuntime{})
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocActive) {
		t.Fatalf("row %+v err %v", row, err)
	}
	verdict, err := db.Queries().LatestEnforcementVerdict(ctx, row.ID)
	if err != nil || verdict.Passed != 1 || verdict.PolicyGeneration != 1 || verdict.BudgetGeneration != 1 {
		t.Fatalf("verdict %+v err %v", verdict, err)
	}
}

func TestVG07WrongParentDoesNotActivate(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	parent := "platform-workload-p.slice"
	view := passingView(parent)
	view.Ancestors = []string{"other.slice"}
	loop := cgroupLoop(db, &recordingCapacity{db: db}, parent, view, &fakeRuntime{})
	if err := loop.Pass(ctx); err == nil {
		t.Fatal("expected a failed verdict")
	}
	row, err := db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocReconciling) {
		t.Fatalf("row %+v err %v", row, err)
	}
	verdict, err := db.Queries().LatestEnforcementVerdict(ctx, row.ID)
	if err != nil || verdict.Passed != 0 || verdict.Detail != "wrong parent" {
		t.Fatalf("verdict %+v err %v", verdict, err)
	}
}

func TestAfterCgroupVerifyBeforeActiveSkipsActivate(t *testing.T) {
	t.Setenv("AIC_FAILPOINT", "after_cgroup_verify_before_active")
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	parent := "platform-workload-p.slice"
	loop := cgroupLoop(db, &recordingCapacity{db: db}, parent, passingView(parent), &fakeRuntime{})
	err := loop.Pass(ctx)
	if !errors.Is(err, ErrCrashed) {
		t.Fatal(err)
	}
	row, err := db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocProvisioning) {
		t.Fatalf("row %+v err %v", row, err)
	}
}

func TestVG07RunningMismatchStopsTheWorkload(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := insertAllocation(ctx, db, lifecycle.AllocProvisioning); err != nil {
		t.Fatal(err)
	}
	id := "new"
	fake := &fakeRuntime{found: []Container{{ID: id, Running: true}}}
	parent := "platform-workload-p.slice"
	view := passingView(parent)
	view.MemoryMax = 1
	loop := cgroupLoop(db, &recordingCapacity{db: db}, parent, view, fake)
	runtime := sqlcgen.RuntimeInstance{ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, ContainerID: &id}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.verifyCgroup(ctx, env, runtime); err == nil {
		t.Fatal("expected a failed verdict")
	}
	if fake.stops != 1 {
		t.Fatalf("stops %d", fake.stops)
	}
}

type scriptedCgroup struct{ view CgroupView }

func (s scriptedCgroup) Read(context.Context, string) (CgroupView, error) { return s.view, nil }

func passingView(parent string) CgroupView {
	return CgroupView{
		MemoryMax: 1024, CPUMillis: 100, PidsMax: 16, SwapMax: 0, SubtreeOK: true,
		Controllers: map[string]bool{"cpu": true, "memory": true, "pids": true},
		Ancestors:   []string{parent, "platform-workload.slice", "platform.slice"},
	}
}

func cgroupLoop(db *store.DB, capacity *recordingCapacity, parent string, view CgroupView, fake *fakeRuntime) *Loop {
	n := 0
	return &Loop{
		DB: db, Runtime: fake, Capacity: capacity,
		Now:    func() time.Time { return time.Unix(0, 0).UTC() },
		NewID:  func() string { n++; return fmt.Sprintf("id-%d", n) },
		Policy: Policy{LauncherPath: "/aic-launcher"},
		Slices: stubSlices{parent: parent}, Cgroups: scriptedCgroup{view: view},
	}
}

type recordingCapacity struct{ db *store.DB }

func (c *recordingCapacity) ReserveRuntime(ctx context.Context, projectID, environmentID string, generation, cpu, memory, pids, swap int64) error {
	return insertAllocation(ctx, c.db, lifecycle.AllocReserved)
}

func (c *recordingCapacity) Advance(ctx context.Context, environmentID string, generation int64, event lifecycle.AllocEvent) error {
	row, err := c.db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
		EnvironmentID: environmentID, RuntimeGeneration: generation,
	})
	if err != nil {
		return err
	}
	decision := lifecycle.ApplyAllocation(lifecycle.AllocState(row.State), event)
	if decision.Class != lifecycle.Valid {
		return nil
	}
	n, err := c.db.Queries().UpdateRuntimeAllocationState(ctx, sqlcgen.UpdateRuntimeAllocationStateParams{
		State: decision.Next, ID: row.ID, State_2: row.State,
	})
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("allocation update wrote %d rows", n)
	}
	return nil
}

func (c *recordingCapacity) Admitted(context.Context, string, int64) (bool, error) {
	return true, nil
}

func insertAllocation(ctx context.Context, db *store.DB, state lifecycle.AllocState) error {
	q := db.Queries()
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op-alloc", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "runtime/e/1",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "SUCCEEDED",
		OperationType: "RESERVE_RUNTIME", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		return err
	}
	return q.InsertRuntimeAllocation(ctx, sqlcgen.InsertRuntimeAllocationParams{
		ID: "alloc", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: 1, OperationID: "op-alloc",
		PolicyGeneration: 1, BudgetGeneration: 1, CpuMillis: 100, MemoryBytes: 1024, Pids: 16, SwapBytes: 0,
		State: string(state), CreatedAt: "t",
	})
}
