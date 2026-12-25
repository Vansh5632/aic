package systemd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckRequiresSystemdCgroupV2(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, "cpuset cpu io memory hugetlb pids", "cpu memory pids")
	if err := Check(root, Driver{Name: "cgroupfs", Version: "2"}); err == nil {
		t.Fatal("cgroupfs accepted")
	}
	if err := Check(root, Driver{Name: "systemd", Version: "1"}); err == nil {
		t.Fatal("cgroup v1 accepted")
	}
	if err := Check(root, Driver{Name: "systemd", Version: "2"}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRejectsAMissingController(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, "cpu io pids", "cpu pids")
	if err := Check(root, Driver{Name: "systemd", Version: "2"}); err == nil {
		t.Fatal("missing memory controller accepted")
	}
}

// systemd creates the parents of aicd.service at boot, before EnsureParents.
func TestVG07SliceControllersAreRequiredAfterSetup(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, "cpu memory pids", "cpu memory pids")
	child := filepath.Join(root, PlatformSlice)
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCgroupFiles(t, child, "cpu pids", "cpu")
	if err := Check(root, Driver{Name: "systemd", Version: "2"}); err != nil {
		t.Fatalf("startup refused a slice it has not set up yet: %v", err)
	}
	if err := RequireDelegation(child); err == nil {
		t.Fatal("child slice without memory accepted")
	}
}

func TestEnableDelegationWritesMissingControllers(t *testing.T) {
	dir := t.TempDir()
	writeCgroupFiles(t, dir, "cpu memory pids", "")
	if err := EnableDelegation(dir); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "cgroup.subtree_control"))
	if err != nil || string(body) != "+cpu +memory +pids\n" {
		t.Fatalf("subtree %q err %v", body, err)
	}
}

func TestHostMemoryBytesReadsMemTotal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meminfo")
	if err := os.WriteFile(path, []byte("MemTotal:       2048 kB\nMemFree: 1 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := HostMemoryBytes(path)
	if err != nil || got != 2048*1024 {
		t.Fatalf("got %d err %v", got, err)
	}
}

func writeCgroupFiles(t *testing.T, dir, controllers, subtree string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.controllers"), []byte(controllers+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte(subtree+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
