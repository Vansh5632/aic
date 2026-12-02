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
