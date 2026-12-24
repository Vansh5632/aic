package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/store"
)

type quietDocker struct{}

func (quietDocker) ListAIC(context.Context) ([]Container, error) { return nil, nil }
func (quietDocker) Inspect(context.Context, string) (Container, error) {
	return Container{}, nil
}

func TestFR63ExportBecomesAvailable(t *testing.T) {
	db := openBackupDB(t)
	storageRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(storageRoot, "resources"), 0o700); err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		DB: db, Docker: quietDocker{},
		Config: Config{ExportRoot: t.TempDir(), StorageRoot: storageRoot, Version: "t", Commit: "c"},
	}
	row, err := svc.Create(context.Background(), "nightly", nil)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := svc.Get(context.Background(), row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == "AVAILABLE" {
			if _, err := Verify(filepath.Join(svc.Config.ExportRoot, "nightly")); err != nil {
				t.Fatal(err)
			}
			closed, err := db.Closed(context.Background())
			if err != nil || closed {
				t.Fatalf("barrier closed %v %v", closed, err)
			}
			return
		}
		if got.State == "FAILED" {
			t.Fatalf("export failed: %s", got.Failure)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("export did not become AVAILABLE")
}

func TestFR63ExportRootOverlap(t *testing.T) {
	root := t.TempDir()
	storageRoot := filepath.Join(root, "storage")
	nested := filepath.Join(storageRoot, "exports")
	sibling := filepath.Join(root, "exports")
	for _, dir := range []string{storageRoot, nested, sibling} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckExportRoot(nested, storageRoot, ""); err == nil {
		t.Fatal("a nested export root was accepted")
	}
	err := CheckExportRoot(sibling, storageRoot, "")
	if err == nil || !strings.Contains(err.Error(), "same filesystem") {
		t.Fatalf("sibling export root: %v", err)
	}
}

func openBackupDB(t *testing.T) *store.DB {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "migrations", "001_lifecycle.sql")); err == nil {
			db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), filepath.Join(dir, "migrations"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			return db
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations not found")
		}
		dir = parent
	}
}
