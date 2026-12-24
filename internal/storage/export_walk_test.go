package storage

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFR64WalkKeepsNonUTF8Name(t *testing.T) {
	dir := t.TempDir()
	name := string([]byte{0xff, 'x'})
	if err := os.WriteFile(filepath.Join(dir, name), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := WalkPayload(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if string(entry.Path) == name && entry.Type == "FILE" && entry.Size == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("entries %+v", entries)
	}
}

func TestFR64WalkRecordsHardLink(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	entries, err := WalkPayload(dir)
	if err != nil {
		t.Fatal(err)
	}
	var links int
	for _, entry := range entries {
		if entry.Type == "HARDLINK" {
			links++
			if string(entry.HardlinkTarget) != "a" && string(entry.HardlinkTarget) != "b" {
				t.Fatalf("target %q", entry.HardlinkTarget)
			}
		}
	}
	if links != 1 {
		t.Fatalf("hard links %d in %+v", links, entries)
	}
}

func TestFR64WalkRecordsSocketAndEmptyDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "sock")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: sock}); err != nil {
		unix.Close(fd)
		t.Fatal(err)
	}
	unix.Close(fd)
	entries, err := WalkPayload(dir)
	if err != nil {
		t.Fatal(err)
	}
	var sawSock, sawEmpty bool
	for _, entry := range entries {
		if string(entry.Path) == "sock" && entry.Type == "SOCKET" {
			sawSock = true
		}
		if string(entry.Path) == "empty" && entry.Type == "DIR" {
			sawEmpty = true
		}
	}
	if !sawSock || !sawEmpty {
		t.Fatalf("socket %v empty %v in %+v", sawSock, sawEmpty, entries)
	}
}

func TestFR64WalkRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WalkPayload(dir); err == nil {
		t.Fatal("FIFO was accepted")
	}
}

func TestFR64WalkKeepsSetuid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bin")
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	entries, err := WalkPayload(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if string(entry.Path) == "bin" {
			if entry.Mode&unix.S_ISUID == 0 {
				t.Fatalf("mode %o", entry.Mode)
			}
			return
		}
	}
	t.Fatal("setuid file missing")
}

func TestFR64WalkRefusesEscapingHardLink(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "payload")
	if err := os.Mkdir(payload, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(payload, "inside")); err != nil {
		t.Fatal(err)
	}
	if _, err := WalkPayload(payload); err == nil {
		t.Fatal("hard link leaving the resource was accepted")
	}
}

func TestFR64RestoreRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "empty"), 0o750); err != nil {
		t.Fatal(err)
	}
	name := string([]byte{'n', 0xfe})
	if err := os.WriteFile(filepath.Join(src, name), []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(src, name), filepath.Join(src, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("empty", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(src, "sock")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: sock}); err != nil {
		unix.Close(fd)
		t.Fatal(err)
	}
	unix.Close(fd)
	entries, err := WalkPayload(src)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := PrepareRoots(root, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	host := Host{Root: root, UID: os.Getuid(), GID: os.Getgid()}
	if _, err := host.PublishExact("res1", func(stage string) error {
		return RestorePayload(src, filepath.Join(stage, "payload"), entries, OwnerMap{}, OwnerMap{})
	}); err != nil {
		t.Fatal(err)
	}
	gotRoot := filepath.Join(root, "resources", "res1", "payload")
	got, err := WalkPayload(gotRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(entries) {
		t.Fatalf("got %d entries, want %d", len(got), len(entries))
	}
	info, err := os.Lstat(filepath.Join(gotRoot, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("restored sock mode %s", info.Mode())
	}
}

func TestFR64MapOwnerKeepsHostID(t *testing.T) {
	uid, gid, err := MapOwner(7, 8, OwnerMap{Enabled: true, SubuidStart: 100000, SubuidCount: 65536, SubgidStart: 100000, SubgidCount: 65536}, OwnerMap{Enabled: true, SubuidStart: 200000, SubuidCount: 65536, SubgidStart: 200000, SubgidCount: 65536})
	if err != nil {
		t.Fatal(err)
	}
	if uid != 7 || gid != 8 {
		t.Fatalf("mapped %d %d", uid, gid)
	}
}

func TestFR64MapOwnerRewritesContainerID(t *testing.T) {
	src := OwnerMap{Enabled: true, SubuidStart: 100000, SubuidCount: 65536, SubgidStart: 100000, SubgidCount: 65536}
	dst := OwnerMap{Enabled: true, SubuidStart: 200000, SubuidCount: 65536, SubgidStart: 200000, SubgidCount: 65536}
	uid, gid, err := MapOwner(100005, 100006, src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if uid != 200005 || gid != 200006 {
		t.Fatalf("mapped %d %d", uid, gid)
	}
}

func TestFR64MapOwnerRefusesRemapMismatch(t *testing.T) {
	_, _, err := MapOwner(1, 1, OwnerMap{Enabled: true, SubuidStart: 100000, SubuidCount: 10}, OwnerMap{})
	if err == nil {
		t.Fatal("remap mismatch was accepted")
	}
}
