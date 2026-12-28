package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestMountPointFromPicksTheLongestPrefix(t *testing.T) {
	info := "36 35 98:0 / / rw - xfs /dev/sda1 rw\n37 36 98:1 / /var/lib/aic rw,prjquota - xfs /dev/sdb1 rw\n"
	got, err := quotaSpecialFrom(info, "/var/lib/aic/m6/storage")
	if err != nil || got != "/dev/sdb1" {
		t.Fatalf("got %s err %v", got, err)
	}
}

func TestXFSQuotaStructLayout(t *testing.T) {
	if unsafe.Sizeof(fsxattr{}) != 28 {
		t.Fatalf("fsxattr %d", unsafe.Sizeof(fsxattr{}))
	}
	if unsafe.Sizeof(fsDiskQuota{}) != 112 {
		t.Fatalf("fs_disk_quota %d", unsafe.Sizeof(fsDiskQuota{}))
	}
	if unsafe.Sizeof(xfsBstat{}) != 136 {
		t.Fatalf("xfs_bstat %d", unsafe.Sizeof(xfsBstat{}))
	}
	if unsafe.Offsetof(xfsBstat{}.ProjidLo) != 112 || unsafe.Offsetof(xfsBstat{}.ProjidHi) != 116 {
		t.Fatalf("projid offsets %d %d", unsafe.Offsetof(xfsBstat{}.ProjidLo), unsafe.Offsetof(xfsBstat{}.ProjidHi))
	}
	if unsafe.Sizeof(xfsFsOpBulkReq{}) != 32 {
		t.Fatalf("xfs_fsop_bulkreq %d", unsafe.Sizeof(xfsFsOpBulkReq{}))
	}
}

func TestFR98SetProjectFileDoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if err := setProjectFile(link, 7); err == nil {
		t.Fatal("stamping a symlink succeeded")
	}

	var st unix.Stat_t
	if err := unix.Lstat(link, &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFLNK {
		t.Fatalf("link mode %#o, want symlink", st.Mode)
	}
	got, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if got != outside {
		t.Fatalf("symlink target %q, want %q", got, outside)
	}
	body, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "keep" {
		t.Fatalf("followed target contents %q", body)
	}
}

func TestFR98SetProjectTreeRejectsUnprovenSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	err := setProjectTree(dir, 7)
	if err == nil {
		t.Fatal("unstamped tree with a symlink was accepted")
	}
	if errors.Is(err, unix.ELOOP) {
		t.Fatalf("walk followed the symlink: %v", err)
	}

	got, err := os.Readlink(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if got != outside {
		t.Fatalf("symlink target %q, want %q", got, outside)
	}
	body, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "keep" {
		t.Fatalf("followed target contents %q", body)
	}
}
