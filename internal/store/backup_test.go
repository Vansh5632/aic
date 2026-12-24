package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFR63OnlineBackupIsOneFile(t *testing.T) {
	db := openTestDB(t)
	dest := filepath.Join(t.TempDir(), "copy.db")
	if err := db.BackupTo(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest + "-wal"); err == nil {
		t.Fatal("backup left a WAL file")
	}
}
