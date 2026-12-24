package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Ioctl and quotactl layouts from linux/fs.h and linux/dqblk_xfs.h.
// Block limits are 512-byte basic blocks.
const (
	fsIOCGetXattr = 0x801c581f
	fsIOCSetXattr = 0x401c5820
	fsProjInherit = 0x200

	qXGetQuota = ('X' << 8) + 3
	qXSetQLim  = ('X' << 8) + 4
	xqmProject = 2

	fsDquotVersion = 1
	fsProjQuota    = 1 << 1
	fsQuotaHard    = (1 << 0) | (1 << 1) | (1 << 2) | (1 << 3)
)

type fsxattr struct {
	Xflags     uint32
	Extsize    uint32
	Nextents   uint32
	Projid     uint32
	Cowextsize uint32
	Pad        [8]byte
}

type fsDiskQuota struct {
	Version                        int8
	Flags                          int8
	Fieldmask                      uint16
	ID                             uint32
	BlkHard, BlkSoft               uint64
	InoHard, InoSoft               uint64
	Bcount, Icount                 uint64
	Itimer, Btimer                 int32
	Iwarns, Bwarns                 uint16
	ItimerHi, BtimerHi, RtbtimerHi int8
	Pad2                           int8
	RtbHard, RtbSoft, Rtbcount     uint64
	Rtbtimer                       int32
	Rtbwarns                       uint16
	Pad3                           int16
	Pad4                           [8]byte
}

// XFSQuota applies project quotas with the Linux project-id ioctl and quotactl.
type XFSQuota struct{}

func (XFSQuota) SetProject(dir string, projid uint32, limit QuotaLimit) error {
	if err := setProjectTree(dir, projid); err != nil {
		return err
	}
	return setQuota(dir, projid, limit)
}

func (XFSQuota) GetProject(dir string, projid uint32) (QuotaLimit, error) {
	got, err := getQuota(dir, projid)
	if errors.Is(err, unix.ENOENT) {
		// XFS drops the dquot once every limit is zero, so the next read
		// is absence. That is a verified zero, not a failed read.
		return QuotaLimit{}, nil
	}
	if err != nil {
		return QuotaLimit{}, err
	}
	return QuotaLimit{Bytes: got.BlkHard * quotaBlock, Inodes: got.InoHard}, nil
}

func (XFSQuota) ClearProject(dir string, projid uint32) error {
	return setQuota(dir, projid, QuotaLimit{})
}

// ProjectInUse reports whether the filesystem already has a dquot for projid.
func ProjectInUse(dir string, projid uint32) (bool, error) {
	got, err := getQuota(dir, projid)
	if err != nil {
		if err == unix.ENOENT {
			return false, nil
		}
		return false, err
	}
	return got.BlkHard != 0 || got.InoHard != 0 || got.Bcount != 0 || got.Icount != 0, nil
}

// setProjectTree stamps dir and the inodes already created under it.
// Project inheritance does not move a child that existed before the flag.
func setProjectTree(dir string, projid uint32) error {
	if err := setProjectID(dir, projid); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			if err := setProjectTree(path, projid); err != nil {
				return err
			}
			continue
		}
		if err := setProjectFile(path, projid); err != nil {
			return err
		}
	}
	return nil
}

func setProjectFile(path string, projid uint32) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	attr, err := getFsxattr(fd)
	if err != nil {
		return err
	}
	attr.Projid = projid
	if err := setFsxattr(fd, attr); err != nil {
		return err
	}
	back, err := getFsxattr(fd)
	if err != nil {
		return err
	}
	if back.Projid != projid {
		return unix.EIO
	}
	return nil
}

func setProjectID(dir string, projid uint32) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	attr, err := getFsxattr(fd)
	if err != nil {
		return err
	}
	attr.Projid = projid
	attr.Xflags |= fsProjInherit
	if err := setFsxattr(fd, attr); err != nil {
		return err
	}
	back, err := getFsxattr(fd)
	if err != nil {
		return err
	}
	if back.Projid != projid || back.Xflags&fsProjInherit == 0 {
		return unix.EIO
	}
	return nil
}

func getFsxattr(fd int) (fsxattr, error) {
	var attr fsxattr
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(fsIOCGetXattr), uintptr(unsafe.Pointer(&attr)))
	if errno != 0 {
		return fsxattr{}, errno
	}
	return attr, nil
}

func setFsxattr(fd int, attr fsxattr) error {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(fsIOCSetXattr), uintptr(unsafe.Pointer(&attr)))
	if errno != 0 {
		return errno
	}
	return nil
}

func setQuota(dir string, projid uint32, limit QuotaLimit) error {
	mount, err := quotaSpecial(dir)
	if err != nil {
		return err
	}
	q := fsDiskQuota{
		Version: fsDquotVersion, Flags: fsProjQuota, Fieldmask: fsQuotaHard, ID: projid,
		BlkHard: limit.Bytes / quotaBlock, BlkSoft: limit.Bytes / quotaBlock,
		InoHard: limit.Inodes, InoSoft: limit.Inodes,
	}
	return quotactl(qXSetQLim, mount, projid, &q)
}

func getQuota(dir string, projid uint32) (fsDiskQuota, error) {
	mount, err := quotaSpecial(dir)
	if err != nil {
		return fsDiskQuota{}, err
	}
	q := fsDiskQuota{Version: fsDquotVersion}
	if err := quotactl(qXGetQuota, mount, projid, &q); err != nil {
		return fsDiskQuota{}, err
	}
	return q, nil
}

func quotaSpecial(path string) (string, error) {
	text, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	return quotaSpecialFrom(string(text), path)
}

func quotaSpecialFrom(info, path string) (string, error) {
	bestPoint, bestSource := "", ""
	for _, line := range strings.Split(info, "\n") {
		parts := strings.SplitN(line, " - ", 2)
		fields := strings.Fields(parts[0])
		if len(fields) < 5 || len(parts) != 2 {
			continue
		}
		point := fields[4]
		sourceFields := strings.Fields(parts[1])
		if len(sourceFields) < 2 {
			continue
		}
		if point == path || strings.HasPrefix(path, point+"/") {
			if len(point) > len(bestPoint) {
				bestPoint = point
				bestSource = sourceFields[1]
			}
		}
	}
	if bestPoint == "" {
		return "", fmt.Errorf("no mount point for %s", path)
	}
	if strings.HasPrefix(bestSource, "/dev/") {
		return bestSource, nil
	}
	return bestPoint, nil
}

func quotactl(cmd uint, dir string, projid uint32, q *fsDiskQuota) error {
	path, err := unix.BytePtrFromString(dir)
	if err != nil {
		return err
	}
	packed := uintptr(cmd<<8) | xqmProject
	_, _, errno := unix.Syscall6(unix.SYS_QUOTACTL, packed, uintptr(unsafe.Pointer(path)), uintptr(projid), uintptr(unsafe.Pointer(q)), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
