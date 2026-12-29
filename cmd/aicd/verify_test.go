package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyBackupRequiresFrom(t *testing.T) {
	err := runVerifyBackup(nil)
	if err == nil {
		t.Fatal("verify-backup accepted a missing export directory")
	}
	if !strings.Contains(err.Error(), "--from") {
		t.Fatalf("verify-backup refusal: %v", err)
	}
}

func TestVerifyBackupRejectsCorruptExport(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "aic.db"), []byte("not-a-database"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runVerifyBackup([]string{"--from", dir})
	if err == nil {
		t.Fatal("verify-backup accepted a corrupt export")
	}
}
