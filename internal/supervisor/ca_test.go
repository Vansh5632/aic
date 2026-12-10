package supervisor

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIssueBindsRuntimeGeneration(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue("abc", 2)
	if err != nil {
		t.Fatal(err)
	}
	cert := readCert(t, filepath.Join(issued.Dir, fileClientCert))
	id, generation, ok := RuntimeIdentity(cert)
	if !ok || id != "abc" || generation != 2 {
		t.Fatalf("identity %s %d %v", id, generation, ok)
	}
	if cert.SerialNumber.Text(16) != issued.Serial {
		t.Fatalf("serial %s", issued.Serial)
	}
	info, err := os.Stat(filepath.Join(issued.Dir, fileClientKey))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %o", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(issued.Dir, fileCAKey)); !os.IsNotExist(err) {
		t.Fatal("runtime directory holds the authority key")
	}
}

func TestRemoveRefusesParentPath(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.Remove(".."); err == nil {
		t.Fatal("parent path was removed")
	}
}

func TestIssueRejectsRuntimeIDPathEscape(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "authority")
	ca, err := Open(root, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue("../x", 1)
	if err == nil || err.Error() != "runtime identity is required" {
		t.Fatalf("Issue: %v", err)
	}
	if issued.Dir != "" {
		t.Fatalf("Issue wrote %s", issued.Dir)
	}
	if _, err := os.Stat(filepath.Join(root, "x")); !os.IsNotExist(err) {
		t.Fatalf("runtime id escaped the runtime directory: %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "authority" {
		t.Fatalf("directory created outside the authority directory")
	}
	if err := ca.Remove("../x"); err == nil || err.Error() != "runtime identity is required" {
		t.Fatalf("Remove: %v", err)
	}
	if got, want := ca.Dir("../x"), filepath.Join(root, runtimeDirName); got != want {
		t.Fatalf("Dir = %s, want %s", got, want)
	}
	if got, want := ca.Dir("abc"), filepath.Join(root, runtimeDirName, "abc"); got != want {
		t.Fatalf("Dir = %s, want %s", got, want)
	}
}

func readCert(t *testing.T, path string) *x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("empty certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
