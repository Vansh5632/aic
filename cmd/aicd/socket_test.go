package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareSocketLeavesExistingDirectoryMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if err := prepareSocket(filepath.Join(dir, "aicd.sock")); err != nil {
		t.Fatalf("prepareSocket: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode = %o, want 700", info.Mode().Perm())
	}
}

func TestPrepareSocketCreatesDirectoryAt0750(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "aic")

	if err := prepareSocket(filepath.Join(dir, "aicd.sock")); err != nil {
		t.Fatalf("prepareSocket: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o750 {
		t.Fatalf("directory mode = %o, want 750", info.Mode().Perm())
	}
}
