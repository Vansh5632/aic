package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vansh5632/aic/internal/network"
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
	body, err := network.QuarantineGuard("aic_quarantine", "aic_quarantine_br", "filter - 30", "aicbr", network.QuarantineScope{All: true})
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

// nft words the error for a missing table differently when a similar name is
// loaded, so neither command may depend on that text.
func TestVG06DeleteAndBootStateDoNotReadErrorText(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	stub := "#!/bin/sh\nif [ \"$2\" = list ]; then cat \"" + filepath.Join(dir, "tables") + "\"; else cat >>\"" + log + "\"; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIC_NFT", filepath.Join(dir, "nft"))
	if code := deleteTables("aic_boot", "aic_boot_br"); code != 0 {
		t.Fatal(code)
	}
	body, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := "table inet aic_boot\ndelete table inet aic_boot\ntable bridge aic_boot_br\ndelete table bridge aic_boot_br\n"
	if string(body) != want {
		t.Fatalf("transaction:\n%s", body)
	}
	for table, state := range map[string]string{"aic_boot_x": "absent", "aic_boot": "present"} {
		doc := `{"nftables":[{"metainfo":{"version":"1"}},{"table":{"family":"inet","name":"` + table + `","handle":1}}]}`
		if err := os.WriteFile(filepath.Join(dir, "tables"), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stdout
		os.Stdout = write
		code := bootState([]string{"--inet-table", "aic_boot", "--bridge-table", "aic_boot_br"})
		os.Stdout = old
		_ = write.Close()
		out := make([]byte, 64)
		n, _ := read.Read(out)
		if code != 0 || strings.TrimSpace(string(out[:n])) != state {
			t.Fatalf("%s: code %d state %q", table, code, out[:n])
		}
	}
}
