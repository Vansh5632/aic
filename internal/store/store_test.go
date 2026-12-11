package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestPragmasApplied(t *testing.T) {
	db := openTestDB(t)
	var mode string
	if err := db.SQL.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode %s", mode)
	}
	var sync, fk, busy int
	if err := db.SQL.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 2 {
		t.Fatalf("synchronous %d", sync)
	}
	if err := db.SQL.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys %d", fk)
	}
	if err := db.SQL.QueryRow(`PRAGMA busy_timeout`).Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if busy != 5000 {
		t.Fatalf("busy_timeout %d", busy)
	}
}

func TestFR34CrossProjectEnvironmentRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	mustInsertWorkspace(t, ctx, q, "w1")
	mustInsertWorkspace(t, ctx, q, "w2")
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p1", WorkspaceID: "w1", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p2", WorkspaceID: "w2", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p2", WorkspaceID: "w1", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	})
	if err == nil {
		t.Fatal("cross-project environment was accepted")
	}
}

func TestFR13SecondActiveJobRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := insertJob(ctx, q, "j1", "PENDING"); err != nil {
		t.Fatal(err)
	}
	if err := insertJob(ctx, q, "j2", "RUNNING"); err == nil {
		t.Fatal("second active job was accepted")
	}
	reason := "CANCEL"
	rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "CANCELED", TerminationReason: &reason, ID: "j1", Revision: 1,
	})
	if err != nil || rows != 1 {
		t.Fatalf("finish job: rows %d err %v", rows, err)
	}
	if err := insertJob(ctx, q, "j2", "PENDING"); err != nil {
		t.Fatalf("slot should release after a terminal outcome: %v", err)
	}
}

func TestUpdateJobStatusPreservesOmittedTimestamps(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := insertJob(ctx, q, "j1", "PENDING"); err != nil {
		t.Fatal(err)
	}
	started := "2020-01-01T00:00:00Z"
	rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "STARTING", StartedAt: &started, ID: "j1", Revision: 1,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	rows, err = q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "CANCELING", ID: "j1", Revision: 2,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	job, err := q.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if job.StartedAt == nil || *job.StartedAt != started || job.FinishedAt != nil {
		t.Fatalf("after cancel started %v finished %v", job.StartedAt, job.FinishedAt)
	}
	finished := "2020-01-01T00:01:00Z"
	rows, err = q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "CANCELED", FinishedAt: &finished, ID: "j1", Revision: 3,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	job, err = q.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if job.StartedAt == nil || *job.StartedAt != started || job.FinishedAt == nil || *job.FinishedAt != finished {
		t.Fatalf("terminal started %v finished %v", job.StartedAt, job.FinishedAt)
	}
}

func TestFR26TerminalOutcomeImmutable(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := insertJob(ctx, q, "j1", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{Status: "SUCCEEDED", ID: "j1", Revision: 1})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	_, err = q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{Status: "FAILED", ID: "j1", Revision: 2})
	if err == nil {
		t.Fatal("terminal outcome was overwritten")
	}
}

func TestFR22EpochCannotDecrease(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "r1", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertSession(ctx, sqlcgen.InsertSessionParams{RuntimeInstanceID: "r1", Epoch: 3, UpdatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	_, err := q.UpdateSessionEpoch(ctx, sqlcgen.UpdateSessionEpochParams{Epoch: 2, UpdatedAt: "t2", RuntimeInstanceID: "r1"})
	if err == nil {
		t.Fatal("epoch decreased")
	}
}

func TestGenerationMonotonic(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	first := sqlcgen.InsertRuntimeInstanceParams{ID: "r1", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t"}
	if err := q.InsertRuntimeInstance(ctx, first); err != nil {
		t.Fatal(err)
	}
	again := first
	again.ID = "r2"
	if err := q.InsertRuntimeInstance(ctx, again); err == nil {
		t.Fatal("generation 1 was reused")
	}
	next := first
	next.ID = "r3"
	next.Generation = 2
	if err := q.InsertRuntimeInstance(ctx, next); err != nil {
		t.Fatal(err)
	}
}

func TestIllegalJobStatusRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := insertJob(ctx, q, "j1", "NOPE"); err == nil {
		t.Fatal("illegal status accepted")
	}
}

func TestFR61KillWriteLoopIntegrity(t *testing.T) {
	if os.Getenv("AIC_WRITE_LOOP") == "1" {
		db, err := Open(os.Getenv("AIC_DB"), os.Getenv("AIC_MIGRATIONS"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for i := 0; ; i++ {
			_, err := db.SQL.Exec(`INSERT INTO workspaces (id, name, created_at) VALUES (?, ?, ?)`,
				fmt.Sprintf("w%d", i), "loop", "2026-11-30T00:00:00Z")
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}
	path := filepath.Join(t.TempDir(), "aic.db")
	cmd := exec.Command(os.Args[0], "-test.run=TestFR61KillWriteLoopIntegrity")
	cmd.Env = append(os.Environ(), "AIC_WRITE_LOOP=1", "AIC_DB="+path, "AIC_MIGRATIONS="+migrationsDir(t))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = cmd.Process.Wait()
	db, err := Open(path, migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	if err := db.SQL.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check = %s", integrity)
	}
	var fk string
	err = db.SQL.QueryRow(`PRAGMA foreign_key_check`).Scan(&fk)
	if err != sql.ErrNoRows {
		t.Fatalf("foreign_key_check: %v %s", err, fk)
	}
}

func TestHistoryDeleteRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := insertJob(ctx, q, "j1", "PENDING"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.ExecContext(ctx, `DELETE FROM jobs WHERE id = 'j1'`); err == nil {
		t.Fatal("job delete was accepted")
	}
}

func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "aic.db"), migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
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

func mustInsertWorkspace(t *testing.T, ctx context.Context, q *sqlcgen.Queries, id string) {
	t.Helper()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: id, Name: id, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
}

func seedEnv(t *testing.T, ctx context.Context, q *sqlcgen.Queries) {
	t.Helper()
	mustInsertWorkspace(t, ctx, q, "w")
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFR04DuplicateNameMigrationFails(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	only := filepath.Join(root, "migrations")
	if err := os.Mkdir(only, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(migrationsDir(t), "001_lifecycle.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(only, "001_lifecycle.sql"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "aic.db")
	db, err := Open(path, only)
	if err != nil {
		t.Fatal(err)
	}
	q := db.Queries()
	mustInsertWorkspace(t, ctx, q, "w")
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"e1", "e2"} {
		if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
			ID: id, ProjectID: "p", WorkspaceID: "w", Name: "web",
			DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(path, migrationsDir(t))
	var dup *DuplicateNamesError
	if !errorsAs(err, &dup) {
		t.Fatalf("got %v", err)
	}
	if len(dup.Pairs) != 1 || dup.Pairs[0] != "p/web" {
		t.Fatalf("pairs %v", dup.Pairs)
	}
	kept, err := Open(path, only)
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	var migrated int
	if err := kept.SQL.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = '002_m3.sql'`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if migrated != 0 {
		t.Fatalf("failed migration was recorded: %d", migrated)
	}
	rows, err := kept.SQL.Query(`SELECT id FROM environments WHERE project_id = 'p' AND name = 'web' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "e1" || ids[1] != "e2" {
		t.Fatalf("rows after refused migration: %v", ids)
	}
}

func TestFR04NameReuseAfterVerifiedDelete(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if _, err := db.SQL.Exec(`UPDATE environments SET desired_state = 'DELETED', observed_state = 'ABSENT' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e2", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatalf("name should be reusable after verified deletion: %v", err)
	}
	err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e3", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "STOPPED", CreatedAt: "t",
	})
	if err == nil {
		t.Fatal("duplicate live name was accepted")
	}
}

func TestFR30SnapshotImmutable(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "r1", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertRuntimeConfig(ctx, sqlcgen.InsertRuntimeConfigParams{
		RuntimeInstanceID: "r1", ImageRef: "alpine:3", ResolvedImageID: "sha256:abc",
		CpuMillis: 500, MemoryBytes: 64 << 20, Pids: 128,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.Exec(`UPDATE runtime_configs SET cpu_millis = 100 WHERE runtime_instance_id = 'r1'`); err == nil {
		t.Fatal("snapshot update was accepted")
	}
	if _, err := db.SQL.Exec(`DELETE FROM runtime_configs WHERE runtime_instance_id = 'r1'`); err == nil {
		t.Fatal("snapshot delete was accepted")
	}
}

func TestFR27TerminationRecordImmutable(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := insertJob(ctx, q, "j1", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "k",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "EXECUTING",
		OperationType: "CANCEL_JOB", TargetID: "j1", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertTermination(ctx, sqlcgen.InsertTerminationParams{
		OperationID: "op", JobID: "j1", Reason: "CANCEL",
		JobCancelGraceMs: 10000, RuntimeStopGraceMs: 15000, TerminationVerifyMs: 5000,
		JobCancelDeadline: "t1", RuntimeStopDeadline: "t2", VerifyDeadline: "t3", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.Exec(`UPDATE terminations SET reason = 'TIMEOUT' WHERE operation_id = 'op'`); err == nil {
		t.Fatal("termination update was accepted")
	}
	if _, err := db.SQL.Exec(`DELETE FROM terminations WHERE operation_id = 'op'`); err == nil {
		t.Fatal("termination delete was accepted")
	}
}

func TestFR67_CrossProjectNetworkBindingRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	mustInsertWorkspace(t, ctx, q, "w1")
	mustInsertWorkspace(t, ctx, q, "w2")
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p1", WorkspaceID: "w1", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p2", WorkspaceID: "w2", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e2", ProjectID: "p2", WorkspaceID: "w2", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p1", Name: "net", Profile: "INTERNAL", State: "ALLOCATING", Generation: 1, Quarantined: 0, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	err := q.InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
		ID: "b", ProjectID: "p2", EnvironmentID: "e2", NetworkID: "n", Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: "t",
	})
	if err == nil {
		t.Fatal("cross-project network binding was accepted")
	}
}

func TestFR68_SecondWorkloadBindingRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "ALLOCATING", Generation: 1, Quarantined: 0, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	first := sqlcgen.InsertNetworkBindingParams{
		ID: "b1", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: "t",
	}
	if err := q.InsertNetworkBinding(ctx, first); err != nil {
		t.Fatal(err)
	}
	first.ID = "b2"
	if err := q.InsertNetworkBinding(ctx, first); err == nil {
		t.Fatal("second workload binding was accepted")
	}
	if _, err := db.SQL.Exec(`UPDATE network_resources SET state = 'DELETED' WHERE id = 'n'`); err == nil {
		t.Fatal("unlisted network transition was accepted")
	}
}

func TestFR70_OverlappingSubnetRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "ALLOCATING", Generation: 1, Quarantined: 0, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertSubnetAllocation(ctx, sqlcgen.InsertSubnetAllocationParams{
		ID: "s1", ProjectID: "p", NetworkID: "n", StartAddr: 100, EndAddr: 200, Prefix: 26, State: "RESERVED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	err := q.InsertSubnetAllocation(ctx, sqlcgen.InsertSubnetAllocationParams{
		ID: "s2", ProjectID: "p", NetworkID: "n", StartAddr: 150, EndAddr: 250, Prefix: 26, State: "RESERVED", CreatedAt: "t",
	})
	if err == nil {
		t.Fatal("overlapping subnet was accepted")
	}
}

func TestFR77_DuplicateAliasRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	seedEnv(t, ctx, q)
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "ALLOCATING", Generation: 1, Quarantined: 0, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	row := sqlcgen.InsertAliasReservationParams{
		ID: "a1", ProjectID: "p", NetworkID: "n", EnvironmentID: "e", NormalizedAlias: "api", State: "RESERVED", CreatedAt: "t",
	}
	if err := q.InsertAliasReservation(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.ID = "a2"
	if err := q.InsertAliasReservation(ctx, row); err == nil {
		t.Fatal("duplicate alias was accepted")
	}
}

func insertJob(ctx context.Context, q *sqlcgen.Queries, id, status string) error {
	return q.InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: id, EnvironmentID: "e", ProjectID: "p", Status: status, Revision: 1, CreatedAt: "t",
	})
}

func errorsAs(err error, target **DuplicateNamesError) bool {
	return errors.As(err, target)
}

// Keep database/sql imported for the constraint error type in case tests compare it.
var _ = sql.ErrNoRows
