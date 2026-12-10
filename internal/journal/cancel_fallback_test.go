package journal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR26UnreachableLauncherStopsTheWorkload(t *testing.T) {
	db, fake, side := seedCancelingJob(t, true)
	ctx := context.Background()
	loop := cancelLoop(db, fake, side, func(context.Context, string) (Launcher, func(), error) {
		return nil, nil, errors.New("dial failed")
	})
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	assertCanceledWorkload(t, ctx, db, fake, side, "c1")
}

func TestFR26HungLauncherCancelStopsTheWorkload(t *testing.T) {
	db, fake, side := seedCancelingJob(t, true)
	ctx := context.Background()
	launcher := &fakeLauncher{instance: "inst", hangCancel: true}
	loop := cancelLoop(db, fake, side, func(context.Context, string) (Launcher, func(), error) {
		return launcher, func() {}, nil
	})
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.cancels != 1 {
		t.Fatalf("cancels %d", launcher.cancels)
	}
	assertCanceledWorkload(t, ctx, db, fake, side, "c1")
}

func TestFR26NonEmptyGroupAfterGraceStopsTheWorkload(t *testing.T) {
	db, fake, side := seedCancelingJob(t, true)
	ctx := context.Background()
	launcher := &fakeLauncher{instance: "inst", cancel: AttemptView{Present: true, Phase: "EXITED", GroupEmpty: false}}
	loop := cancelLoop(db, fake, side, func(context.Context, string) (Launcher, func(), error) {
		return launcher, func() {}, nil
	})
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.cancels != 1 {
		t.Fatalf("cancels %d", launcher.cancels)
	}
	assertCanceledWorkload(t, ctx, db, fake, side, "c1")
}

func TestFR26AmbiguousStopStaysCancelingAndCharged(t *testing.T) {
	db, fake, side := seedCancelingJob(t, true)
	ctx := context.Background()
	fake.stopErr = errors.New("stop ambiguous")
	loop := cancelLoop(db, fake, side, func(context.Context, string) (Launcher, func(), error) {
		return nil, nil, errors.New("dial failed")
	})
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil || job.Status != "CANCELING" {
		t.Fatalf("job %+v err %v", job, err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil || env.DesiredState != "RUNNING" {
		t.Fatalf("env %+v err %v", env, err)
	}
	row, err := db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocActive) {
		t.Fatalf("allocation %+v err %v", row, err)
	}
	if side.stops != 0 {
		t.Fatalf("sidecar stops %d", side.stops)
	}
}

func TestFR26OlderGenerationDoesNotStopTheNewerContainer(t *testing.T) {
	db, fake, side := seedCancelingJob(t, false)
	ctx := context.Background()
	fake.found = []Container{{ID: "newer", Running: true, Status: "running"}}
	loop := cancelLoop(db, fake, side, func(context.Context, string) (Launcher, func(), error) {
		return nil, nil, errors.New("dial failed")
	})
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.stops != 0 || fake.stoppedID != "" {
		t.Fatalf("stops %d id %s", fake.stops, fake.stoppedID)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil || job.Status != "CANCELING" {
		t.Fatalf("job %+v err %v", job, err)
	}
}

func seedCancelingJob(t *testing.T, halt bool) (*store.DB, *fakeRuntime, *fakeSidecar) {
	t.Helper()
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "CANCELING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	generation := int64(1)
	if err := db.Queries().InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
		ID: "a", JobID: "j", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: &generation, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := insertAllocation(ctx, db, lifecycle.AllocActive); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op-cancel", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "cancel-job",
		Fingerprint: []byte("c"), Payload: []byte("c"), State: "SUCCEEDED",
		OperationType: "CANCEL_JOB", TargetID: "j", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	past := "2026-12-01T00:00:00Z"
	if err := db.Queries().InsertTermination(ctx, sqlcgen.InsertTerminationParams{
		OperationID: "op-cancel", JobID: "j", Reason: "CANCEL",
		JobCancelGraceMs: 10000, RuntimeStopGraceMs: 15000, TerminationVerifyMs: 5000,
		JobCancelDeadline: past, RuntimeStopDeadline: past, VerifyDeadline: past, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true, Status: "running"}}, stopHalts: halt}
	return db, fake, &fakeSidecar{}
}

func cancelLoop(db *store.DB, fake *fakeRuntime, side *fakeSidecar, dial Dial) *Loop {
	return &Loop{
		DB: db, Runtime: fake, Sidecars: side, Dial: dial,
		Now:    func() time.Time { return time.Date(2026, 12, 2, 0, 0, 30, 0, time.UTC) },
		NewID:  func() string { return "id" },
		Policy: Policy{JobCancel: 10 * time.Second, RuntimeStop: 15 * time.Second, Verify: 5 * time.Second},
	}
}

func assertCanceledWorkload(t *testing.T, ctx context.Context, db *store.DB, fake *fakeRuntime, side *fakeSidecar, containerID string) {
	t.Helper()
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil || job.Status != "CANCELED" {
		t.Fatalf("job %+v err %v", job, err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil || env.DesiredState != "RUNNING" {
		t.Fatalf("env %+v err %v", env, err)
	}
	row, err := db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || row.State != string(lifecycle.AllocActive) {
		t.Fatalf("allocation %+v err %v", row, err)
	}
	if fake.stops != 1 || fake.stoppedID != containerID || side.stops != 0 {
		t.Fatalf("stops %d id %s sidecar %d", fake.stops, fake.stoppedID, side.stops)
	}
}
