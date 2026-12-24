package backup

import (
	"context"
	"testing"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

type goneDocker struct{}

func (goneDocker) ListAIC(context.Context) ([]Container, error) { return nil, nil }
func (goneDocker) Inspect(context.Context, string) (Container, error) {
	return Container{}, ErrNotFound
}

func TestBR09FirstStartCancelsPendingJob(t *testing.T) {
	db := openBackupDB(t)
	ctx := context.Background()
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "env", DesiredState: "STOPPED", DesiredRevision: 2, ObservedState: "STOPPED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	exportID := "ex1"
	if _, err := db.Queries().SetRestorePending(ctx, sqlcgen.SetRestorePendingParams{ExportID: &exportID, UpdatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	start := &FirstStart{DB: db, Docker: goneDocker{}}
	if err := start.Run(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "CANCELED" {
		t.Fatalf("job %s", job.Status)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != "ABSENT" || env.DesiredState != "STOPPED" {
		t.Fatalf("environment %+v", env)
	}
	restore, err := db.Queries().GetRestoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if restore.Pending != 0 {
		t.Fatal("restore still pending")
	}
	if err := start.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBR09FirstStartRepeatsAfterAPartialCancel(t *testing.T) {
	db := openBackupDB(t)
	ctx := context.Background()
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "env", DesiredState: "STOPPED", DesiredRevision: 2, ObservedState: "STOPPED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	exportID := "ex1"
	if _, err := db.Queries().SetRestorePending(ctx, sqlcgen.SetRestorePendingParams{ExportID: &exportID, UpdatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	start := &FirstStart{DB: db, Docker: goneDocker{}}
	if err := start.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Queries().SetRestorePending(ctx, sqlcgen.SetRestorePendingParams{ExportID: &exportID, UpdatedAt: "t2"}); err != nil {
		t.Fatal(err)
	}
	if err := start.Run(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "CANCELED" {
		t.Fatalf("job %s", job.Status)
	}
}

func TestFR66FirstStartRefusesALiveContainer(t *testing.T) {
	db := openBackupDB(t)
	ctx := context.Background()
	exportID := "ex1"
	if _, err := db.Queries().SetRestorePending(ctx, sqlcgen.SetRestorePendingParams{ExportID: &exportID, UpdatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	start := &FirstStart{DB: db, Docker: liveDocker{}}
	if err := start.Run(ctx); err == nil {
		t.Fatal("live container accepted")
	}
	restore, err := db.Queries().GetRestoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if restore.Pending != 1 {
		t.Fatal("restore mark cleared after a refused first start")
	}
}

type liveDocker struct{}

func (liveDocker) ListAIC(context.Context) ([]Container, error) {
	return []Container{{ID: "c1", Running: false}}, nil
}
func (liveDocker) Inspect(context.Context, string) (Container, error) {
	return Container{ID: "c1"}, nil
}
