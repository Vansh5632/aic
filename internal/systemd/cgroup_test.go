package systemd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCgroupRelative(t *testing.T) {
	got, err := ParseCgroupRelative("0::/platform.slice/platform-workload.slice/docker-abc.scope\n")
	if err != nil || got != "platform.slice/platform-workload.slice/docker-abc.scope" {
		t.Fatalf("got %q err %v", got, err)
	}
	if _, err := ParseCgroupRelative("0::/\n"); err == nil {
		t.Fatal("root cgroup")
	}
}

func TestVG07ReadCgroupMatchesTheReservation(t *testing.T) {
	root := t.TempDir()
	rel := filepath.Join(PlatformSlice, WorkloadSlice, "platform-workload-0123456789abcdef0123456789abcdef.slice", "docker-abc.scope")
	writeCgroup(t, root, rel, "1024", "10000 100000", "16", "0", "cpu memory pids")
	snap, err := ReadCgroup(root, rel)
	if err != nil {
		t.Fatal(err)
	}
	if snap.MemoryMax != 1024 || snap.CPUMillis != 100 || snap.PidsMax != 16 || snap.SwapMax != 0 || snap.Unlimited || !snap.SubtreeOK {
		t.Fatalf("snap %+v", snap)
	}
	if !snap.Controllers["cpu"] || !snap.Controllers["memory"] || !snap.Controllers["pids"] {
		t.Fatalf("controllers %+v", snap.Controllers)
	}
	if len(snap.Ancestors) == 0 || snap.Ancestors[0] != "platform-workload-0123456789abcdef0123456789abcdef.slice" {
		t.Fatalf("ancestors %v", snap.Ancestors)
	}
}

func TestVG07ReadCgroupUnlimitedIsNotAMatch(t *testing.T) {
	root := t.TempDir()
	rel := filepath.Join(PlatformSlice, "docker-abc.scope")
	writeCgroup(t, root, rel, "max", "max", "16", "0", "cpu memory pids")
	snap, err := ReadCgroup(root, rel)
	if err != nil || !snap.Unlimited {
		t.Fatalf("snap %+v err %v", snap, err)
	}
}

func TestVG07ReadCgroupUnlimitedQuotaWithPeriod(t *testing.T) {
	root := t.TempDir()
	rel := "aic-m6-wrong"
	writeCgroup(t, root, rel, "max", "max 100000", "max", "max", "cpu memory pids")
	snap, err := ReadCgroup(root, rel)
	if err != nil || !snap.Unlimited {
		t.Fatalf("snap %+v err %v", snap, err)
	}
	if len(snap.Ancestors) != 0 {
		t.Fatalf("ancestors %v", snap.Ancestors)
	}
}

func TestVG07ReadCgroupMissingControllerFile(t *testing.T) {
	root := t.TempDir()
	rel := filepath.Join(PlatformSlice, WorkloadSlice, "platform-workload-0123456789abcdef0123456789abcdef.slice", "bare", "leaf")
	if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	snap, err := ReadCgroup(root, rel)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Controllers["cpu"] || snap.Controllers["memory"] || snap.Controllers["pids"] || snap.SubtreeOK {
		t.Fatalf("snap %+v", snap)
	}
	if len(snap.Ancestors) == 0 || snap.Ancestors[0] != "bare" {
		t.Fatalf("ancestors %v", snap.Ancestors)
	}
}

func TestReadCgroupMissingLeaf(t *testing.T) {
	_, err := ReadCgroup(t.TempDir(), PlatformSlice+"/missing.scope")
	if err != ErrCgroupMissing {
		t.Fatalf("err %v", err)
	}
}

func writeCgroup(t *testing.T, root, rel, memory, cpu, pids, swap, controllers string) {
	t.Helper()
	leaf := filepath.Join(root, rel)
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"memory.max": memory, "cpu.max": cpu, "pids.max": pids,
		"memory.swap.max": swap, "cgroup.controllers": controllers,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(leaf, name), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Dir(leaf)
	for dir != root {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("cpu memory pids\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(dir) == PlatformSlice {
			break
		}
		dir = filepath.Dir(dir)
	}
}
