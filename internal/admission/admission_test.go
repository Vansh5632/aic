package admission

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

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
	job, err := svc.SubmitJob(ctx, "j", env.ID)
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
	_, err = svc.SubmitJob(ctx, "j2", env.ID)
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
	if _, err := svc.SubmitJob(ctx, "j", env.ID); !errors.Is(err, ErrRejected) {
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
			_, err := svc.SubmitJob(context.Background(), key, env.ID)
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

func TestAuthorizeLaunchRecordsAttempt(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	env := seedRunning(t, svc)
	job, err := svc.SubmitJob(ctx, "j", env.ID)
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
