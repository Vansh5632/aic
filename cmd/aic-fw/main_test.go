package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPolicyFileRejectsNonRoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.nft")
	if err := os.WriteFile(path, []byte("table inet aic_filter {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		t.Skip("running as root")
	}
	if err := policyFileOK(path); err == nil {
		t.Fatal("non-root policy was accepted")
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := policyFileOK(path); err == nil {
		t.Fatal("world-writable policy was accepted")
	}
}

func TestQuarantineHasNoHostPolicyDrop(t *testing.T) {
	body, err := quarantineBody("aic_quarantine", "aic_quarantine_br", "filter - 30", "aicbr")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "policy drop") || strings.Contains(body, "flush table") {
		t.Fatalf("quarantine was not scoped:\n%s", body)
	}
}

func TestRemoveRefusesProtectedTable(t *testing.T) {
	if err := refuseProtected("aic_boot", []string{"aic_boot", "aic_quarantine"}); err == nil {
		t.Fatal("remove deleted a boot table")
	}
}
