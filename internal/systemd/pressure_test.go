package systemd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseSomeAvg10(t *testing.T) {
	text := "some avg10=50.00 avg60=1.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"
	got, err := ParseSomeAvg10(text)
	if err != nil || got != 500000 {
		t.Fatalf("got %d err %v", got, err)
	}
}

func TestReadPressureUsesTheHighestSource(t *testing.T) {
	proc := t.TempDir()
	cgroup := t.TempDir()
	writePressure(t, filepath.Join(proc, "cpu"), "1.00")
	writePressure(t, filepath.Join(proc, "memory"), "2.00")
	writePressure(t, filepath.Join(proc, "io"), "3.00")
	if err := os.MkdirAll(filepath.Join(cgroup, PlatformSlice), 0o755); err != nil {
		t.Fatal(err)
	}
	writePressure(t, filepath.Join(cgroup, PlatformSlice, "cpu.pressure"), "40.00")
	nested := filepath.Join(cgroup, PlatformSlice, ControlSlice)
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	writePressure(t, filepath.Join(nested, "memory.pressure"), "80.00")
	sample, err := ReadPressure(proc, cgroup)
	if err != nil || !sample.OK || sample.CPU != 400000 || sample.Memory != 800000 || sample.IO != 30000 {
		t.Fatalf("sample %+v err %v", sample, err)
	}
}

func writePressure(t *testing.T, path, avg10 string) {
	t.Helper()
	body := "some avg10=" + avg10 + " avg60=0.00 avg300=0.00 total=0\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
