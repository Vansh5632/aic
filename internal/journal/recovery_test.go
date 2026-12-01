package journal

import (
	"context"
	"errors"
	"testing"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestNoteConflictPreservesJob(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	seedJob(t, db, "STARTING", true)
	current := storedIdentity()
	report := current
	report.AttemptID = "other"
	if err := NoteConflict(ctx, tx, current, report, "f1", "t"); err != nil {
		t.Fatal(err)
	}
	job := mustJob(t, db)
	if job.Status != "STARTING" || job.Revision != 1 {
		t.Fatalf("job status %s revision %d", job.Status, job.Revision)
	}
	rows := mustFindings(t, db, "a")
	if len(rows) != 1 || rows[0].Exhausted != 0 || rows[0].Source != SourceGenerationAttempt || rows[0].Finding != "attempt other" {
		t.Fatalf("findings %+v", rows)
	}
	stale := current
	stale.Epoch = 0
	if err := NoteConflict(ctx, tx, current, stale, "f2", "t"); !errors.Is(err, ErrNotConflicting) {
		t.Fatalf("stale got %v", err)
	}
	if got := mustFindings(t, db, "a"); len(got) != 1 {
		t.Fatalf("stale wrote %d findings", len(got))
	}
}

func TestNoteConflictMissingAttempt(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	seedJob(t, db, "PENDING", false)
	current := storedIdentity()
	report := current
	report.AttemptID = "other"
	if err := NoteConflict(ctx, tx, current, report, "f1", "t"); !errors.Is(err, ErrAttemptMissing) {
		t.Fatalf("got %v", err)
	}
	report = current
	report.EnvironmentID = "other"
	if err := NoteConflict(ctx, tx, current, report, "f2", "t"); !errors.Is(err, ErrAttemptMissing) {
		t.Fatalf("missing attempt got %v", err)
	}
	if got := mustFindings(t, db, "a"); len(got) != 0 {
		t.Fatalf("wrote %d findings", len(got))
	}
}

func TestCommitLostPartialLeavesStatus(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	seedJob(t, db, "STARTING", true)
	recordSources(t, tx, recoverySources[:3])
	decision, err := CommitLost(ctx, tx, "j", "a", "t-lost")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Class != lifecycle.Unlisted || decision.Next != string(lifecycle.JobStarting) {
		t.Fatalf("decision %+v", decision)
	}
	job := mustJob(t, db)
	if job.Status != "STARTING" || job.Revision != 1 {
		t.Fatalf("job status %s revision %d", job.Status, job.Revision)
	}
}

func TestCommitLostCommitsAndStays(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	seedJob(t, db, "PENDING", true)
	recordSources(t, tx, recoverySources)
	decision, err := CommitLost(ctx, tx, "j", "a", "t-lost")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Class != lifecycle.Unlisted || decision.Next != string(lifecycle.JobPending) {
		t.Fatalf("pending decision %+v", decision)
	}
	rows, err := db.Queries().UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: string(lifecycle.JobStarting), ID: "j", Revision: 1,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	decision, err = CommitLost(ctx, tx, "j", "a", "t-lost")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Class != lifecycle.Valid || decision.Next != string(lifecycle.JobLost) {
		t.Fatalf("lost decision %+v", decision)
	}
	job := mustJob(t, db)
	if job.Status != "LOST" || job.Revision != 3 || job.FinishedAt == nil || *job.FinishedAt != "t-lost" {
		t.Fatalf("job %+v", job)
	}
	decision, err = CommitLost(ctx, tx, "j", "a", "later")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Class != lifecycle.TerminalPreserved || decision.Next != string(lifecycle.JobLost) {
		t.Fatalf("second decision %+v", decision)
	}
	again := mustJob(t, db)
	if again.Status != "LOST" || again.Revision != job.Revision || again.FinishedAt == nil || *again.FinishedAt != "t-lost" {
		t.Fatalf("second write changed job to %+v", again)
	}
}

func recordSources(t *testing.T, tx Tx, sources []string) {
	t.Helper()
	ctx := context.Background()
	for i, source := range sources {
		finding := FindingObserved
		switch i {
		case 0:
			finding = FindingAbsentOrRetired
		case 1:
			finding = FindingDelayedExecutionPrevented
		case 2:
			finding = FindingNoTrustworthyOutcome
		}
		err := RecordFinding(ctx, tx, sqlcgen.InsertRecoveryFindingParams{
			ID: "finding-" + source, JobID: "j", AttemptID: "a", Source: source,
			Finding: finding, Exhausted: 1, CreatedAt: "t",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func seedJob(t *testing.T, db *store.DB, status string, withAttempt bool) {
	t.Helper()
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: status, Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if !withAttempt {
		return
	}
	if err := q.InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
		ID: "a", JobID: "j", EnvironmentID: "e", ProjectID: "p", ProcessObserved: 0, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func storedIdentity() lifecycle.Identity {
	return lifecycle.Identity{
		EnvironmentID: "e", Generation: 1, JobID: "j", AttemptID: "a", Epoch: 1, Revision: 1,
	}
}

func mustJob(t *testing.T, db *store.DB) sqlcgen.Job {
	t.Helper()
	job, err := db.Queries().GetJob(context.Background(), "j")
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func mustFindings(t *testing.T, db *store.DB, attemptID string) []sqlcgen.RecoveryFinding {
	t.Helper()
	rows, err := db.Queries().ListRecoveryFindingsByAttempt(context.Background(), attemptID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
