package admission

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR94DoubleReserveDoesNotCreateASecondCharge(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != string(lifecycle.AllocReserved) {
		t.Fatalf("rows %+v", rows)
	}
	err = svc.ReserveRuntime(ctx, "p", "e", 1, 100, 2048, 16, 0)
	if !errors.Is(err, journal.ErrConflict) {
		t.Fatalf("err %v", err)
	}
	rows, err = svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 1 || rows[0].MemoryBytes != 1024 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
}

func TestFR94StopThenStartReusesTheChargedAllocation(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetConfig(ctx, "cfg", "p", "env", "img", 100, 1024, 16); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocExecute); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocVerified); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Stop(ctx, "stop", "p", "env", Durations{Verify: time.Second}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Start(ctx, "start-again", "p", "env")
	if err != nil {
		t.Fatal(err)
	}
	if got.DesiredState != lifecycle.DesiredRunning {
		t.Fatalf("desired %s", got.DesiredState)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 1 || rows[0].RuntimeGeneration != 1 || rows[0].State != string(lifecycle.AllocActive) {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	class, err := svc.AdmissionClass(ctx, "e")
	if err != nil || class != "" {
		t.Fatalf("class %s err %v", class, err)
	}
}

func TestFR94RecreateMayChargeTheSuccessor(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetConfig(ctx, "cfg", "p", "env", "img", 100, 1024, 16); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Start(ctx, "start-again", "p", "env")
	if err != nil {
		t.Fatal(err)
	}
	if got.DesiredState != lifecycle.DesiredRunning {
		t.Fatalf("desired %s", got.DesiredState)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 1 || rows[0].RuntimeGeneration != 1 {
		t.Fatalf("after start %+v err %v", rows, err)
	}
	err = svc.ReserveRuntime(ctx, "p", "e", 2, 100, 1024, 16, 0)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("without recreate err %v", err)
	}
	if err := svc.DB.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op-recreate", ScopeType: scopeProject, ScopeID: "p", IdempotencyKey: "recreate",
		Fingerprint: []byte("r"), Payload: []byte("r"), State: string(lifecycle.OpExecuting),
		OperationType: opRecreate, TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 2, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	rows, err = svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 2 || rows[0].RuntimeGeneration != 1 || rows[1].RuntimeGeneration != 2 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	err = svc.ReserveRuntime(ctx, "p", "e", 3, 100, 1024, 16, 0)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("third generation err %v", err)
	}
}

func TestFR94MatchingQueuedStartDoesNotChargeAgain(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: "op-start", ScopeType: scopeProject, ScopeID: "p", IdempotencyKey: "queued-start",
			Fingerprint: []byte("s"), Payload: []byte("s"), State: string(lifecycle.OpSucceeded),
			OperationType: opStart, TargetID: "e", Revision: 1, CreatedAt: "t",
		}); err != nil {
			return err
		}
		envID := "e"
		return svc.enqueue(ctx, q, QueueRuntime, "p", &envID, nil, "op-start", "queued-start", Demand{CPU: 100, Memory: 1024, Pids: 16})
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	class, err := svc.AdmissionClass(ctx, "e")
	if err != nil || class != ClassAdmitted {
		t.Fatalf("class %s err %v", class, err)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 1 || rows[0].RuntimeGeneration != 1 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
}

func TestFR94StaleReleaseKeepsTheNewerCharge(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 2, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	err := svc.Advance(ctx, "e", 1, lifecycle.AllocRetire)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("err %v", err)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 1 || rows[0].RuntimeGeneration != 2 || rows[0].State != string(lifecycle.AllocReserved) {
		t.Fatalf("rows %+v err %v", rows, err)
	}
}

func TestFR94DuplicateContainerEndsBlocked(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocExecute); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocAmbiguous); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocMismatch); err != nil {
		t.Fatal(err)
	}
	row, err := svc.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocBlocked) {
		t.Fatalf("row %+v err %v", row, err)
	}
	err = svc.ReserveRuntime(ctx, "p", "e", 2, 100, 1024, 16, 0)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("second reserve err %v", err)
	}
}

func TestFR94ReleasedGenerationIsNotRecharged(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	for _, event := range []lifecycle.AllocEvent{lifecycle.AllocExecute, lifecycle.AllocVerified, lifecycle.AllocRetire, lifecycle.AllocReleasedEv} {
		if err := svc.Advance(ctx, "e", 1, event); err != nil {
			t.Fatal(event, err)
		}
	}
	err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("released re-charge err %v", err)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("charged %+v err %v", rows, err)
	}
	row, err := svc.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocReleased) {
		t.Fatalf("row %+v err %v", row, err)
	}
}

func TestFR97PositiveSwapDoesNotFitTheZeroPool(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 1)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("err %v", err)
	}
}

func TestFR98RuntimeReleaseLeavesTheStorageReservation(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op-s", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "storage", Fingerprint: []byte("s"),
		Payload: []byte("s"), State: "SUCCEEDED", OperationType: "RESERVE_STORAGE", TargetID: "res", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.SQL.ExecContext(ctx, `INSERT INTO storage_resources (
		id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid, created_at
	) VALUES ('res', 'p', 'DATA', 'READY', 1, 'res', 1, 1, 't')`); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertStorageReservation(ctx, sqlcgen.InsertStorageReservationParams{
		ID: "sq", ResourceID: "res", ProjectID: "p", XfsProjid: 7, ByteQuota: 10, InodeQuota: 10,
		State: string(lifecycle.AllocActive), OperationID: "op-s", PolicyGeneration: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	for _, event := range []lifecycle.AllocEvent{lifecycle.AllocExecute, lifecycle.AllocVerified, lifecycle.AllocRetire, lifecycle.AllocReleasedEv} {
		if err := svc.Advance(ctx, "e", 1, event); err != nil {
			t.Fatal(event, err)
		}
	}
	got, err := svc.DB.Queries().GetOpenStorageReservation(ctx, "res")
	if err != nil || got.State != string(lifecycle.AllocActive) || got.XfsProjid != 7 {
		t.Fatalf("reservation %+v err %v", got, err)
	}
}

func TestShrinkingThePoolMarksOverallocatedAndKeepsTheCharge(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	policy := samplePolicy()
	if err := svc.EnsurePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	policy.WorkloadMemory = 512
	if err := svc.EnsurePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	row, err := svc.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.MemoryBytes != 1024 {
		t.Fatalf("charge %+v err %v", row, err)
	}
	stored, err := svc.DB.Queries().GetHostPolicy(ctx)
	if err != nil || stored.Overallocated != 1 || stored.Generation != 2 || stored.WorkloadMemoryBytes != 512 {
		t.Fatalf("policy %+v err %v", stored, err)
	}
}

func TestVG07OlderVerdictDoesNotAdmit(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "p", "e", 1, 100, 1024, 16, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocExecute); err != nil {
		t.Fatal(err)
	}
	if err := svc.Advance(ctx, "e", 1, lifecycle.AllocVerified); err != nil {
		t.Fatal(err)
	}
	ok, err := svc.Admitted(ctx, "e", 1)
	if err != nil || ok {
		t.Fatalf("missing verdict admitted %v err %v", ok, err)
	}
	row, err := svc.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertEnforcementVerdict(ctx, sqlcgen.InsertEnforcementVerdictParams{
		ID: "old", AllocationID: row.ID, RuntimeGeneration: 1, PolicyGeneration: 99, BudgetGeneration: 1,
		Passed: 1, CreatedAt: "t1",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = svc.Admitted(ctx, "e", 1)
	if err != nil || ok {
		t.Fatalf("older verdict admitted %v err %v", ok, err)
	}
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitJob(ctx, "j-early", "e", nil, 0); !errors.Is(err, ErrRejected) {
		t.Fatalf("submit err %v", err)
	}
	if err := svc.DB.Queries().InsertEnforcementVerdict(ctx, sqlcgen.InsertEnforcementVerdictParams{
		ID: "current", AllocationID: row.ID, RuntimeGeneration: 1, PolicyGeneration: 1, BudgetGeneration: 1,
		Passed: 1, CreatedAt: "t2",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = svc.Admitted(ctx, "e", 1)
	if err != nil || !ok {
		t.Fatalf("current verdict admitted %v err %v", ok, err)
	}
	if _, err := svc.SubmitJob(ctx, "j", "e", nil, 0); err != nil {
		t.Fatal(err)
	}
}

func seedLedgerEnv(t *testing.T, svc *Service) {
	t.Helper()
	ctx := context.Background()
	q := svc.DB.Queries()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "env",
		DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func samplePolicy() PolicyInput {
	return PolicyInput{
		WorkloadCPU: 1000, WorkloadMemory: 4096, WorkloadPids: 100, WorkloadSwap: 0,
		ControlCPU: 100, ControlMemory: 2048, ControlPids: 20, ControlSwap: 0,
		HeadroomMemory: 1024, ControlMemoryLow: 256, CPUWeight: 100,
		OvercommitNum: 1, OvercommitDen: 1, StorageBytes: 4096, StorageInodes: 100,
		PSICpuHigh: 5, PSICpuLow: 1, PSIMemoryHigh: 5, PSIMemoryLow: 1, PSIIOHigh: 5, PSIIOLow: 1,
		PSISample: time.Second, PSISustain: time.Second, PSIRecovery: time.Second,
	}
}
