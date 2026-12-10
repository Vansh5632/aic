package admission

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR100StorageAdmitChargesBeforeTheNextHead(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	const bytes int64 = 4096
	const inodes int64 = 10
	policy := samplePolicy()
	policy.StorageBytes = bytes
	policy.StorageInodes = 100
	if err := svc.EnsurePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	for _, res := range []struct {
		id     string
		projid int64
	}{{"res-a", 1}, {"res-b", 2}} {
		op := "op-" + res.id
		if err := svc.DB.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: op, ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: res.id, Fingerprint: []byte(res.id),
			Payload: []byte(res.id), State: "SUCCEEDED", OperationType: "RESERVE_STORAGE", TargetID: res.id, Revision: 1, CreatedAt: "t",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.DB.SQL.ExecContext(ctx, `INSERT INTO storage_resources (
			id, project_id, kind, state, generation, backend_object_id, owner_uid, owner_gid, created_at, xfs_projid
		) VALUES (?, 'p', 'DATA', 'READY', 1, ?, 1, 1, 't', ?)`, res.id, res.id, res.projid); err != nil {
			t.Fatal(err)
		}
		if err := svc.EnqueueStorage(ctx, "p", res.id, op, "key-"+res.id, bytes, inodes); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, "res-a")
	if err != nil {
		t.Fatal(err)
	}
	if open.State == string(lifecycle.AllocReleased) || open.State != string(lifecycle.AllocReserved) ||
		open.ByteQuota != bytes || open.InodeQuota != inodes || open.XfsProjid != 1 ||
		open.ProjectID != "p" || open.ResourceID != "res-a" || open.OperationID != "op-res-a" || open.PolicyGeneration != 1 {
		t.Fatalf("reservation %+v", open)
	}
	if _, err := svc.DB.Queries().GetOpenStorageReservation(ctx, "res-b"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second reservation err %v", err)
	}
	second := "res-b"
	rows, err := svc.DB.Queries().ListAdmissionByResource(ctx, &second)
	if err != nil || len(rows) == 0 || rows[len(rows)-1].Class != ClassWaitingCapacity {
		t.Fatalf("second class %+v err %v", rows, err)
	}
}

func TestVG13RestartKeepsEnqueueOrder(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedTwoProjects(t, svc)
	policy := samplePolicy()
	policy.WorkloadMemory = 100000
	if err := svc.EnsurePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := insertOp(ctx, q, "op-a"); err != nil {
			return err
		}
		if err := insertOp(ctx, q, "op-b"); err != nil {
			return err
		}
		ea, eb := "ea", "eb"
		if err := svc.enqueue(ctx, q, QueueRuntime, "a", &ea, nil, "op-a", "start-a", Demand{CPU: 100, Memory: 100, Pids: 1}); err != nil {
			return err
		}
		return svc.enqueue(ctx, q, QueueRuntime, "b", &eb, nil, "op-b", "start-b", Demand{CPU: 100, Memory: 100, Pids: 1})
	}); err != nil {
		t.Fatal(err)
	}
	restarted := &Service{DB: svc.DB, Now: svc.Now, NewID: svc.NewID}
	admitted, err := restarted.admitNext(ctx)
	if err != nil || !admitted {
		t.Fatalf("admitted %v err %v", admitted, err)
	}
	classA, err := restarted.AdmissionClass(ctx, "ea")
	if err != nil || classA != ClassAdmitted {
		t.Fatalf("ea %s err %v", classA, err)
	}
	classB, err := restarted.AdmissionClass(ctx, "eb")
	if err != nil || classB != ClassQueued {
		t.Fatalf("eb %s err %v", classB, err)
	}
	row, err := restarted.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "ea", RuntimeGeneration: 1})
	if err != nil || row.State != "RESERVED" || row.MemoryBytes != 100 {
		t.Fatalf("allocation %+v err %v", row, err)
	}
}

func TestVG13WaitingHeadBlocksTheSameProject(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedTwoProjects(t, svc)
	if err := svc.DB.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "ea2", ProjectID: "a", WorkspaceID: "w", Name: "ea2",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	policy := samplePolicy()
	policy.WorkloadMemory = 1000
	if err := svc.EnsurePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "a", "hold", 1, 100, 300, 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		for _, id := range []string{"op-big", "op-small", "op-other"} {
			if err := insertOp(ctx, q, id); err != nil {
				return err
			}
		}
		ea, ea2, eb := "ea", "ea2", "eb"
		if err := svc.enqueue(ctx, q, QueueRuntime, "a", &ea, nil, "op-big", "big", Demand{CPU: 100, Memory: 800, Pids: 1}); err != nil {
			return err
		}
		if err := svc.enqueue(ctx, q, QueueRuntime, "b", &eb, nil, "op-other", "other", Demand{CPU: 100, Memory: 100, Pids: 1}); err != nil {
			return err
		}
		return svc.enqueue(ctx, q, QueueRuntime, "a", &ea2, nil, "op-small", "small", Demand{CPU: 100, Memory: 100, Pids: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	big, err := svc.AdmissionClass(ctx, "ea")
	if err != nil || big != ClassWaitingCapacity {
		t.Fatalf("big %s err %v", big, err)
	}
	small, err := svc.AdmissionClass(ctx, "ea2")
	if err != nil || small != ClassQueued {
		t.Fatalf("small %s err %v", small, err)
	}
	other, err := svc.AdmissionClass(ctx, "eb")
	if err != nil || other != ClassAdmitted {
		t.Fatalf("other %s err %v", other, err)
	}
}

func TestVG13ScheduleStopsWhenTheHostPoolIsShort(t *testing.T) {
	svc := newSvc(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	seedTwoProjects(t, svc)
	policy := samplePolicy()
	policy.WorkloadMemory = 1000
	if err := svc.EnsurePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReserveRuntime(ctx, "a", "hold", 1, 100, 600, 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		for _, id := range []string{"op-a", "op-b"} {
			if err := insertOp(ctx, q, id); err != nil {
				return err
			}
		}
		ea, eb := "ea", "eb"
		if err := svc.enqueue(ctx, q, QueueRuntime, "a", &ea, nil, "op-a", "start-a", Demand{CPU: 100, Memory: 500, Pids: 1}); err != nil {
			return err
		}
		return svc.enqueue(ctx, q, QueueRuntime, "b", &eb, nil, "op-b", "start-b", Demand{CPU: 100, Memory: 500, Pids: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"ea", "eb"} {
		class, err := svc.AdmissionClass(ctx, env)
		if err != nil || class != ClassWaitingCapacity {
			t.Fatalf("%s %s err %v", env, class, err)
		}
	}
}

func TestDeleteCancelsAWaitingStart(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetConfig(ctx, "cfg", "p", "env", "img", 100, 100000, 16); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(ctx, "start", "p", "env"); err != nil {
		t.Fatal(err)
	}
	class, err := svc.AdmissionClass(ctx, "e")
	if err != nil || class != ClassUnschedulable {
		t.Fatalf("class %s err %v", class, err)
	}
	if _, err := svc.Delete(ctx, "del", "p", "env", Durations{Verify: time.Second}); err != nil {
		t.Fatal(err)
	}
	class, err = svc.AdmissionClass(ctx, "e")
	if err != nil || class != ClassCanceled {
		t.Fatalf("after delete %s err %v", class, err)
	}
	if err := svc.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("rows %+v err %v", rows, err)
	}
}

func TestCancelWaitingIsIdempotent(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedTwoProjects(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := insertOp(ctx, q, "op-a"); err != nil {
			return err
		}
		ea := "ea"
		return svc.enqueue(ctx, q, QueueRuntime, "a", &ea, nil, "op-a", "start-a", Demand{CPU: 100, Memory: 100000, Pids: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CancelWaiting(ctx, "a", "ea", ""); err != nil {
		t.Fatal(err)
	}
	class, err := svc.AdmissionClass(ctx, "ea")
	if err != nil || class != ClassCanceled {
		t.Fatalf("class %s err %v", class, err)
	}
	if err := svc.CancelWaiting(ctx, "a", "ea", ""); err != nil {
		t.Fatal(err)
	}
}

func TestSetProjectBudgetBumpsGeneration(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	row, err := svc.SetProjectBudget(ctx, "p", BudgetInput{Weight: 2})
	if err != nil || row.Weight != 2 || row.BudgetGeneration != 1 || row.CpuMillis != nil {
		t.Fatalf("row %+v err %v", row, err)
	}
	cpu := int64(10)
	row, err = svc.SetProjectBudget(ctx, "p", BudgetInput{Weight: 2, CPU: &cpu})
	if err != nil || row.BudgetGeneration != 2 || row.CpuMillis == nil || *row.CpuMillis != 10 {
		t.Fatalf("row %+v err %v", row, err)
	}
	over := int64(100000)
	if _, err := svc.SetProjectBudget(ctx, "p", BudgetInput{Weight: 2, CPU: &over}); err == nil {
		t.Fatal("budget above the pool")
	}
}

func seedTwoProjects(t *testing.T, svc *Service) {
	t.Helper()
	ctx := context.Background()
	q := svc.DB.Queries()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: id, WorkspaceID: "w", Name: id, CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, env := range []struct{ id, project, name string }{{"ea", "a", "ea"}, {"eb", "b", "eb"}, {"hold", "a", "hold"}} {
		if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
			ID: env.id, ProjectID: env.project, WorkspaceID: "w", Name: env.name,
			DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func insertOp(ctx context.Context, q *sqlcgen.Queries, id string) error {
	return q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: id, ScopeType: "PROJECT", ScopeID: "a", IdempotencyKey: id, Fingerprint: []byte(id),
		Payload: []byte(id), State: "SUCCEEDED", OperationType: "START", TargetID: id, Revision: 1, CreatedAt: "t",
	})
}
