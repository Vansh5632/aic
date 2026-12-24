package admission

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR66CreateWorkspaceRefusedWhenBarrierClosed(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	exportID := "exp1"
	if _, err := svc.DB.Queries().CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{
		ExportID: &exportID, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.CreateWorkspace(ctx, "k", "lab")
	if !errors.Is(err, store.ErrMaintenance) {
		t.Fatalf("got %v", err)
	}
}

func TestCreateWorkspaceIdempotent(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	first, err := svc.CreateWorkspace(ctx, "k", "lab")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateWorkspace(ctx, "k", "lab")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("ids %s and %s", first.ID, second.ID)
	}
	_, err = svc.CreateWorkspace(ctx, "k", "other")
	if !errors.Is(err, journal.ErrConflict) {
		t.Fatalf("got %v", err)
	}
}

func TestCreateResumesAfterIntentCommit(t *testing.T) {
	svc := newSvc(t)
	t.Setenv("AIC_FAILPOINT", "after_intent_commit")
	_, err := svc.CreateWorkspace(context.Background(), "k", "lab")
	if !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("got %v", err)
	}
	t.Setenv("AIC_FAILPOINT", "")
	row, err := svc.CreateWorkspace(context.Background(), "k", "lab")
	if err != nil {
		t.Fatal(err)
	}
	if row.Name != "lab" {
		t.Fatalf("%+v", row)
	}
}

func TestCreateResumesAfterExecutingCommit(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	t.Setenv("AIC_FAILPOINT", "after_executing_commit")
	_, err := svc.CreateWorkspace(ctx, "k", "lab")
	if !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("got %v", err)
	}
	op, err := svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopePlatform, ScopeID: platformScopeID, IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.State != "EXECUTING" {
		t.Fatalf("state %s", op.State)
	}
	if _, err := svc.DB.Queries().GetWorkspace(ctx, op.TargetID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("workspace: %v", err)
	}
	t.Setenv("AIC_FAILPOINT", "")
	row, err := svc.CreateWorkspace(ctx, "k", "lab")
	if err != nil {
		t.Fatal(err)
	}
	if row.ID != op.TargetID || row.Name != "lab" {
		t.Fatalf("%+v", row)
	}
	got, err := svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopePlatform, ScopeID: platformScopeID, IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "SUCCEEDED" {
		t.Fatalf("state %s", got.State)
	}
}

func TestDifferentKeyDoesNotReconcileStuckOperation(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	t.Setenv("AIC_FAILPOINT", "after_executing_commit")
	_, err := svc.CreateWorkspace(ctx, "stuck", "first")
	if !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("got %v", err)
	}
	t.Setenv("AIC_FAILPOINT", "")
	second, err := svc.CreateWorkspace(ctx, "other", "second")
	if err != nil {
		t.Fatal(err)
	}
	stuck, err := svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopePlatform, ScopeID: platformScopeID, IdempotencyKey: "stuck",
	})
	if err != nil {
		t.Fatal(err)
	}
	if stuck.State != "EXECUTING" {
		t.Fatalf("state %s", stuck.State)
	}
	if _, err := svc.DB.Queries().GetWorkspace(ctx, stuck.TargetID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("workspace: %v", err)
	}
	if err := svc.ReconcileIncomplete(ctx); err != nil {
		t.Fatal(err)
	}
	stuck, err = svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopePlatform, ScopeID: platformScopeID, IdempotencyKey: "stuck",
	})
	if err != nil {
		t.Fatal(err)
	}
	if stuck.State != "SUCCEEDED" {
		t.Fatalf("state %s", stuck.State)
	}
	first, err := svc.DB.Queries().GetWorkspace(ctx, stuck.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != "first" {
		t.Fatalf("%+v", first)
	}
	if _, err := svc.DB.Queries().GetWorkspace(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCreateAfterEffectBeforeObserveResolvesOnce(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	t.Setenv("AIC_FAILPOINT", "after_effect_before_observe")
	_, err := svc.CreateWorkspace(ctx, "k", "lab")
	if !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("got %v", err)
	}
	op, err := svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopePlatform, ScopeID: platformScopeID, IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.State != "EXECUTING" {
		t.Fatalf("state %s", op.State)
	}
	existing, err := svc.DB.Queries().GetWorkspace(ctx, op.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIC_FAILPOINT", "")
	row, err := svc.CreateWorkspace(ctx, "k", "lab")
	if err != nil {
		t.Fatal(err)
	}
	if row.ID != existing.ID {
		t.Fatalf("ids %s and %s", existing.ID, row.ID)
	}
	got, err := svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopePlatform, ScopeID: platformScopeID, IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "SUCCEEDED" {
		t.Fatalf("state %s", got.State)
	}
	rows, err := svc.DB.Queries().ListWorkspaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != existing.ID {
		t.Fatalf("workspaces %+v", rows)
	}
}

func TestSubmitWithCommandRequiresLogMaxBytes(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	spec := &apiv1.LaunchSpec{Argv: []string{"echo", "hi"}}
	if _, err := svc.SubmitJob(ctx, "missing", env.ID, spec, 0); !errors.Is(err, ErrRejected) {
		t.Fatalf("omitted log_max_bytes: %v", err)
	}
	if _, err := svc.SubmitJob(ctx, "negative", env.ID, spec, -1); !errors.Is(err, ErrRejected) {
		t.Fatalf("negative log_max_bytes: %v", err)
	}
	if _, err := svc.SubmitJob(ctx, "empty", env.ID, &apiv1.LaunchSpec{}, 32); !errors.Is(err, ErrRejected) {
		t.Fatalf("empty command: %v", err)
	}
	job, err := svc.SubmitJob(ctx, "ok", env.ID, spec, 32)
	if err != nil {
		t.Fatal(err)
	}
	if job.LogMaxBytes == nil || *job.LogMaxBytes != 32 {
		t.Fatalf("log_max_bytes %+v", job.LogMaxBytes)
	}
}

func TestSetConfigSameKeyDifferentImageConflicts(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	if _, err := svc.SetConfig(ctx, "cfg", env.ProjectID, env.Name, "alpine:3", 100, 1024, 16); err != nil {
		t.Fatal(err)
	}
	_, err := svc.SetConfig(ctx, "cfg", env.ProjectID, env.Name, "other:image", 100, 1024, 16)
	if !errors.Is(err, journal.ErrConflict) {
		t.Fatalf("different image: %v", err)
	}
	got, err := svc.DB.Queries().GetEnvironment(ctx, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DesiredImage == nil || *got.DesiredImage != "alpine:3" {
		t.Fatalf("image changed to %v", got.DesiredImage)
	}
}

func TestSubmitJobSetsDesiredRunning(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	ws, err := svc.CreateWorkspace(ctx, "w", "lab")
	if err != nil {
		t.Fatal(err)
	}
	project, err := svc.CreateProject(ctx, "p", ws.ID, "proj")
	if err != nil {
		t.Fatal(err)
	}
	env, err := svc.CreateEnvironment(ctx, "e", project.ID, "env")
	if err != nil {
		t.Fatal(err)
	}
	if env.DesiredState != "STOPPED" || env.ObservedState != "ABSENT" {
		t.Fatalf("created %+v", env)
	}
	job, err := svc.SubmitJob(ctx, "j", env.ID, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "PENDING" {
		t.Fatalf("status %s", job.Status)
	}
	got, err := svc.DB.Queries().GetEnvironment(ctx, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DesiredState != "RUNNING" || got.DesiredRevision != 2 {
		t.Fatalf("desired %+v", got)
	}
	_, err = svc.SubmitJob(ctx, "j2", env.ID, nil, 0)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("got %v", err)
	}
}

func TestSubmitWhileObservedErrorRejected(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	rows, err := svc.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: "ERROR", ID: env.ID,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	if _, err := svc.SubmitJob(ctx, "j", env.ID, nil, 0); !errors.Is(err, ErrRejected) {
		t.Fatalf("got %v", err)
	}
}

func TestConcurrentSubmitOneSlot(t *testing.T) {
	svc := newSvc(t)
	env := seedRunning(t, svc)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, key := range []string{"a", "b"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			_, err := svc.SubmitJob(context.Background(), key, env.ID, nil, 0)
			errs <- err
		}(key)
	}
	wg.Wait()
	close(errs)
	var failed int
	for err := range errs {
		if err != nil {
			failed++
			if !errors.Is(err, ErrRejected) {
				t.Fatalf("got %v", err)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("want one rejection, got %d", failed)
	}
}

func TestSetDesiredUnknownEnvironmentNotFound(t *testing.T) {
	svc := newSvc(t)
	err := svc.SetDesired(context.Background(), "missing-env", "RUNNING", 1)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestRecreateAuthorizesStopFromRunning(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	got, err := svc.Recreate(ctx, "recreate", env.ProjectID, env.Name, "alpine:3", 100, 1024, 16)
	if err != nil {
		t.Fatal(err)
	}
	if got.DesiredState != "RUNNING" || got.ObservedState != "STOPPING" {
		t.Fatalf("desired %s observed %s", got.DesiredState, got.ObservedState)
	}
}

func TestStopLeavesStoppedObservation(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	rows, err := svc.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: "STOPPED", ID: env.ID,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	durations := Durations{JobCancel: time.Second, RuntimeStop: time.Second, Verify: time.Second}
	got, err := svc.Stop(ctx, "stop", env.ProjectID, env.Name, durations)
	if err != nil {
		t.Fatal(err)
	}
	if got.DesiredState != "STOPPED" || got.ObservedState != "STOPPED" {
		t.Fatalf("desired %s observed %s", got.DesiredState, got.ObservedState)
	}
	again, err := svc.Stop(ctx, "stop-again", env.ProjectID, env.Name, durations)
	if err != nil {
		t.Fatal(err)
	}
	if again.DesiredState != "STOPPED" || again.ObservedState != "STOPPED" {
		t.Fatalf("second stop desired %s observed %s", again.DesiredState, again.ObservedState)
	}
}

func TestCancelPreservesStartedAt(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	job, err := svc.SubmitJob(ctx, "j", env.ID, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	started := "2020-01-01T00:00:00Z"
	rows, err := svc.DB.Queries().UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "PENDING", StartedAt: &started, ID: job.ID, Revision: job.Revision,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	got, err := svc.CancelJob(ctx, "cancel", job.ID, Durations{
		JobCancel: time.Second, RuntimeStop: time.Second, Verify: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "CANCELING" || got.StartedAt == nil || *got.StartedAt != started || got.FinishedAt != nil {
		t.Fatalf("job %+v", got)
	}
}

func TestAuthorizeLaunchRecordsAttempt(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	job, err := svc.SubmitJob(ctx, "j", env.ID, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := svc.AuthorizeLaunch(ctx, job.ID, "attempt-1")
	if err != nil {
		t.Fatal(err)
	}
	if attempt.JobID != job.ID || attempt.ID != "attempt-1" || attempt.ProcessObserved != 0 {
		t.Fatalf("attempt %+v", attempt)
	}
	got, err := svc.DB.Queries().GetJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "STARTING" {
		t.Fatalf("status %s", got.Status)
	}
	if _, err := svc.AuthorizeLaunch(ctx, job.ID, "attempt-2"); !errors.Is(err, ErrRejected) {
		t.Fatalf("second launch got %v", err)
	}
	stored, err := svc.DB.Queries().GetAttempt(ctx, "attempt-1")
	if err != nil {
		t.Fatal(err)
	}
	if stored.JobID != job.ID {
		t.Fatalf("stored attempt %+v", stored)
	}
}

func TestFR22ReplaceSessionEpoch(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt-1", EnvironmentID: env.ID, ProjectID: env.ProjectID, Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.ReplaceSession(ctx, "rt-1", 1); err != nil {
		t.Fatal(err)
	}
	session, err := svc.DB.Queries().GetSession(ctx, "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 1 {
		t.Fatalf("epoch %d", session.Epoch)
	}

	if err := svc.ReplaceSession(ctx, "missing", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing runtime: %v", err)
	}

	if err := svc.ReplaceSession(ctx, "rt-1", 1); !errors.Is(err, ErrRejected) {
		t.Fatalf("equal epoch: %v", err)
	}
	session, err = svc.DB.Queries().GetSession(ctx, "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 1 {
		t.Fatalf("equal epoch wrote %d", session.Epoch)
	}

	if err := svc.ReplaceSession(ctx, "rt-1", 0); !errors.Is(err, ErrRejected) {
		t.Fatalf("lower epoch: %v", err)
	}
	session, err = svc.DB.Queries().GetSession(ctx, "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 1 {
		t.Fatalf("lower epoch wrote %d", session.Epoch)
	}

	if err := svc.ReplaceSession(ctx, "rt-1", 2); err != nil {
		t.Fatal(err)
	}
	session, err = svc.DB.Queries().GetSession(ctx, "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 2 {
		t.Fatalf("epoch %d", session.Epoch)
	}

	if err := svc.ReplaceSession(ctx, "rt-1", 1); !errors.Is(err, ErrRejected) {
		t.Fatalf("decrease: %v", err)
	}
	session, err = svc.DB.Queries().GetSession(ctx, "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 2 {
		t.Fatalf("decrease wrote %d", session.Epoch)
	}
}

func seedRunning(t *testing.T, svc *Service) sqlcgen.Environment {
	t.Helper()
	ctx := context.Background()
	ws, err := svc.CreateWorkspace(ctx, "w", "lab")
	if err != nil {
		t.Fatal(err)
	}
	project, err := svc.CreateProject(ctx, "p", ws.ID, "proj")
	if err != nil {
		t.Fatal(err)
	}
	env, err := svc.CreateEnvironment(ctx, "e", project.ID, "env")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetDesired(ctx, env.ID, "RUNNING", env.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	env, err = svc.DB.Queries().GetEnvironment(ctx, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := svc.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: "RUNNING", ID: env.ID,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	env.ObservedState = "RUNNING"
	return env
}

func newSvc(t *testing.T) *Service {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return New(db)
}

func TestFR22SupervisorEpochLeavesLauncherEpoch(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	insertRuntime(t, svc, env, "rt", 1)
	if err := svc.DB.Queries().InsertSession(ctx, sqlcgen.InsertSessionParams{
		RuntimeInstanceID: "rt", Epoch: 4, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	grant, err := svc.RegisterSupervisor(ctx, SupervisorClaim{
		EnvironmentID: env.ID, RuntimeID: "rt", Generation: 1, SupervisorInstanceID: "side", Serial: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if grant.Epoch != 1 {
		t.Fatalf("supervisor epoch %d", grant.Epoch)
	}
	session, err := svc.DB.Queries().GetSession(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 4 {
		t.Fatalf("launcher epoch %d", session.Epoch)
	}
}

func TestFR22SupervisorEpochCannotDecrease(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	insertRuntime(t, svc, env, "rt", 1)
	if _, err := svc.RegisterSupervisor(ctx, SupervisorClaim{
		EnvironmentID: env.ID, RuntimeID: "rt", Generation: 1, SupervisorInstanceID: "side", Serial: "abc",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RegisterSupervisor(ctx, SupervisorClaim{
		EnvironmentID: env.ID, RuntimeID: "rt", Generation: 1, SupervisorInstanceID: "side", Serial: "abc",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.DB.SQL.ExecContext(ctx, `UPDATE supervisor_sessions SET epoch = 1 WHERE runtime_instance_id = ?`, "rt")
	if err == nil {
		t.Fatal("decreasing supervisor epoch was accepted")
	}
	sess, err := svc.DB.Queries().GetSupervisorSession(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Epoch != 2 {
		t.Fatalf("epoch %d", sess.Epoch)
	}
}

func TestFR22ReportFromOlderEpochRejected(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	insertRuntime(t, svc, env, "rt", 1)
	first, err := svc.RegisterSupervisor(ctx, SupervisorClaim{
		EnvironmentID: env.ID, RuntimeID: "rt", Generation: 1, SupervisorInstanceID: "side", Serial: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.RegisterSupervisor(ctx, SupervisorClaim{
		EnvironmentID: env.ID, RuntimeID: "rt", Generation: 1, SupervisorInstanceID: "side-2", Serial: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Epoch <= first.Epoch {
		t.Fatalf("epoch %d then %d", first.Epoch, second.Epoch)
	}
	if err := svc.ReportSupervisor(ctx, "rt", first.Epoch); !errors.Is(err, journal.ErrStale) {
		t.Fatalf("older report: %v", err)
	}
}

func TestADR0012SubmitRejectedWhileDisconnected(t *testing.T) {
	svc := newSvc(t)
	svc.Now = func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	env := seedRunning(t, svc)
	insertRuntime(t, svc, env, "rt", 1)
	spec := &apiv1.LaunchSpec{Argv: []string{"echo"}}
	if _, err := svc.SubmitJob(ctx, "down", env.ID, spec, 128); !errors.Is(err, ErrRejected) {
		t.Fatalf("disconnected submit: %v", err)
	}
	if _, err := svc.RegisterSupervisor(ctx, SupervisorClaim{
		EnvironmentID: env.ID, RuntimeID: "rt", Generation: 1, SupervisorInstanceID: "side", Serial: "abc",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitJob(ctx, "up", env.ID, spec, 128); err != nil {
		t.Fatal(err)
	}
	past := svc.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	if err := svc.DB.Queries().SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
		SidecarCertSerial: strPtr("abc"), SidecarCertNotAfter: &past, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitJob(ctx, "expired", env.ID, spec, 128); !errors.Is(err, ErrRejected) {
		t.Fatalf("expired submit: %v", err)
	}
}

func insertRuntime(t *testing.T, svc *Service, env sqlcgen.Environment, id string, generation int64) {
	t.Helper()
	ctx := context.Background()
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: id, EnvironmentID: env.ID, ProjectID: env.ProjectID, Generation: generation, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	serial := "abc"
	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if svc.Now != nil {
		until = svc.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	}
	if err := svc.DB.Queries().SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
		SidecarCertSerial: &serial, SidecarCertNotAfter: &until, ID: id,
	}); err != nil {
		t.Fatal(err)
	}
}

func strPtr(v string) *string { return &v }

func migrationsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, "migrations")
		if _, err := os.Stat(filepath.Join(candidate, "001_lifecycle.sql")); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations directory not found")
		}
		dir = parent
	}
}
