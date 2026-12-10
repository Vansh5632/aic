package storage

import (
	"testing"
	"unsafe"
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
}
