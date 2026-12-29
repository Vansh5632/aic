package supervisor

import (
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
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

func TestFR21InspectClientAcceptsIssuedPair(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue("abc", 2)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := ca.InspectClient("abc", 2)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Serial != issued.Serial || seen.Dir != issued.Dir {
		t.Fatalf("inspected %+v, issued %+v", seen, issued)
	}
	id, generation, ok := RuntimeIdentity(readCert(t, filepath.Join(seen.Dir, fileClientCert)))
	if !ok || id != "abc" || generation != 2 {
		t.Fatalf("identity %s %d %v", id, generation, ok)
	}
}

func TestFR21InspectClientRejectsKeyMismatch(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ca.Issue("abc", 1); err != nil {
		t.Fatal(err)
	}
	other, err := ca.Issue("other", 1)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(other.Dir, fileClientKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ca.Dir("abc"), fileClientKey), key, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ca.InspectClient("abc", 1); err == nil {
		t.Fatal("mismatched key was accepted")
	}
}

func TestFR21InspectClientRejectsOtherGeneration(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ca.Issue("abc", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := ca.InspectClient("abc", 2); err == nil {
		t.Fatal("another generation was accepted")
	}
}

func TestFR21InspectClientRejectsOtherRuntime(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := ca.Issue("abc", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ca.Dir("other"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{fileClientCert, fileClientKey, fileCACert} {
		body, err := os.ReadFile(filepath.Join(issued.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ca.Dir("other"), name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ca.InspectClient("other", 1); err == nil {
		t.Fatal("another runtime was accepted")
	}
}

func TestFR21InspectClientRejectsOtherAuthority(t *testing.T) {
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := other.Issue("abc", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ca.Dir("abc"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{fileClientCert, fileClientKey, fileCACert} {
		body, err := os.ReadFile(filepath.Join(issued.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if name == fileClientKey {
			mode = 0o600
		}
		if err := os.WriteFile(filepath.Join(ca.Dir("abc"), name), body, mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ca.InspectClient("abc", 1); err == nil {
		t.Fatal("a pair from another authority was accepted")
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

func openCA(t *testing.T, dir string) *Authority {
	t.Helper()
	ca, err := Open(dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func TestFR21DamagedServerPairIsIssuedAgain(t *testing.T) {
	ip := net.ParseIP("127.0.0.1")
	for name, damage := range map[string]func(dir string) error{
		"empty certificate": func(dir string) error { return os.WriteFile(filepath.Join(dir, fileServerCert), nil, 0o644) },
		"empty key":         func(dir string) error { return os.WriteFile(filepath.Join(dir, fileServerKey), nil, 0o600) },
		"missing key":       func(dir string) error { return os.Remove(filepath.Join(dir, fileServerKey)) },
		"key of another pair": func(dir string) error {
			other, err := Open(filepath.Join(dir, "other"), time.Hour)
			if err != nil {
				return err
			}
			if _, err := other.EnsureServer(ip); err != nil {
				return err
			}
			return os.Rename(filepath.Join(dir, "other", fileServerKey), filepath.Join(dir, fileServerKey))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			ca := openCA(t, dir)
			if _, err := ca.EnsureServer(ip); err != nil {
				t.Fatal(err)
			}
			if err := damage(dir); err != nil {
				t.Fatal(err)
			}
			if _, err := openCA(t, dir).EnsureServer(ip); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFR21UsableServerPairIsKept(t *testing.T) {
	dir := t.TempDir()
	first, err := openCA(t, dir).EnsureServer(net.ParseIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := openCA(t, dir).EnsureServer(net.ParseIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Certificates[0].Certificate[0]) != string(second.Certificates[0].Certificate[0]) {
		t.Fatal("a good pair was replaced")
	}
}

func TestFR21DamagedAuthorityIsNotReplaced(t *testing.T) {
	for _, name := range []string{fileCACert, fileCAKey} {
		for _, how := range []string{"empty", "missing"} {
			t.Run(how+" "+name, func(t *testing.T) {
				dir := t.TempDir()
				if _, err := openCA(t, dir).Issue("rt", 1); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, name)
				var err error
				if how == "empty" {
					err = os.WriteFile(path, nil, 0o600)
				} else {
					err = os.Remove(path)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := Open(dir, time.Hour); err == nil || !strings.Contains(err.Error(), "not replaced automatically") {
					t.Fatalf("error %v", err)
				}
			})
		}
	}
}

// A crash between the key and the certificate leaves only a key.
func TestFR21InterruptedAuthorityCreationStartsOver(t *testing.T) {
	dir := t.TempDir()
	openCA(t, dir)
	if err := os.Remove(filepath.Join(dir, fileCACert)); err != nil {
		t.Fatal(err)
	}
	if _, err := openCA(t, dir).Issue("rt", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadClientTLS(filepath.Join(dir, runtimeDirName, "rt")); err != nil {
		t.Fatal(err)
	}
}
