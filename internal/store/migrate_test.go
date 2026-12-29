package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRefusesUnknownMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aic.db")
	dir := migrationsDir(t)
	db, err := Open(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES ('999_future.sql', 't')`); err != nil {
		t.Fatal(err)
	}
	before, err := db.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	opened, err := Open(path, dir)
	if err == nil {
		_ = opened.Close()
		t.Fatal("Open accepted a database with a migration the directory lacks")
	}
	if !strings.Contains(err.Error(), "999_future.sql") {
		t.Fatalf("error %v does not name 999_future.sql", err)
	}

	kept, err := Open(path, appendUnknown(t, dir, "999_future.sql"))
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	after, err := kept.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("applied migrations changed: before %v after %v", before, after)
	}
}

func TestOpenFreshDatabase(t *testing.T) {
	db := openTestDB(t)
	got, err := db.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := migrationNames(t, migrationsDir(t))
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("applied %v want %v", got, want)
	}
}

func TestOpenUpToDateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aic.db")
	dir := migrationsDir(t)
	db, err := Open(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	got, err := again.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := migrationNames(t, dir)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("applied %v want %v", got, want)
	}
}

func TestOpenOlderDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aic.db")
	full := migrationsDir(t)
	older := olderMigrations(t, full)
	db, err := Open(path, older)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(path, full)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	got, err := upgraded.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := migrationNames(t, full)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("applied %v want %v", got, want)
	}
}

func TestOpenUnknownMigrationAppliesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aic.db")
	full := migrationsDir(t)
	older := olderMigrations(t, full)
	db, err := Open(path, older)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES ('999_future.sql', 't')`); err != nil {
		t.Fatal(err)
	}
	before, err := db.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(path, full)
	if err == nil {
		_ = opened.Close()
		t.Fatal("Open accepted an older database that also records an unknown migration")
	}
	if !strings.Contains(err.Error(), "999_future.sql") {
		t.Fatalf("error %v does not name 999_future.sql", err)
	}
	kept, err := Open(path, appendUnknown(t, older, "999_future.sql"))
	if err != nil {
		t.Fatal(err)
	}
	defer kept.Close()
	after, err := kept.AppliedMigrations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("Open applied a migration after refusing: before %v after %v", before, after)
	}
	for _, name := range after {
		if name == "013_m9b_drift.sql" {
			t.Fatal("later migration was applied after the unknown-migration refusal")
		}
	}
}

func migrationNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func olderMigrations(t *testing.T, full string) string {
	t.Helper()
	dir := t.TempDir()
	names := migrationNames(t, full)
	if len(names) < 2 {
		t.Fatal("need at least two migrations")
	}
	for _, name := range names[:len(names)-1] {
		body, err := os.ReadFile(filepath.Join(full, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func appendUnknown(t *testing.T, dir, name string) string {
	t.Helper()
	out := t.TempDir()
	for _, item := range migrationNames(t, dir) {
		body, err := os.ReadFile(filepath.Join(dir, item))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, item), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(out, name), []byte("-- unknown\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return out
}
