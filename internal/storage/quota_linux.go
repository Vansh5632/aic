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

	// XFS_IOC_FSBULKSTAT_SINGLE = _IOWR('X', 102, struct xfs_fsop_bulkreq)
	xfsIocFsBulkStatSingle = 0xc0205866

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

// xfs_bstat from XFS_IOC_FSBULKSTAT_SINGLE. The qualified 6.8 kernel can
// report a symlink inode project id this way; FS_IOC_FSGETXATTR cannot open
// that inode.
type xfsBstime struct {
	TvSec  int64
	TvNsec int32
	pad    int32
}

type xfsBstat struct {
	Ino        uint64
	Mode       uint16
	Nlink      uint16
	Uid        uint32
	Gid        uint32
	Rdev       uint32
	Blksize    int32
	Size       int64
	Atime      xfsBstime
	Mtime      xfsBstime
	Ctime      xfsBstime
	Blocks     int64
	Xflags     uint32
	Extsize    int32
	Extents    int32
	Gen        uint32
	ProjidLo   uint16
	Forkoff    uint16
	ProjidHi   uint16
	Sick       uint16
	Checked    uint16
	Pad        [2]byte
	Cowextsize uint32
	Dmevmask   uint32
	Dmstate    uint16
	Aextents   uint16
}

type xfsFsOpBulkReq struct {
	Lastip  *uint64
	Icount  int32
	Ubuffer unsafe.Pointer
	Ocount  *int32
}

// XFSQuota applies project quotas with the Linux project-id ioctl and quotactl.
type XFSQuota struct{}

func (XFSQuota) SetProject(dir string, projid uint32, limit QuotaLimit) error {
	if err := setProjectTree(dir, projid); err != nil {
		return err
	}
	return setQuota(dir, projid, limit)
}

// RootInheritsProject reports the project id and inherit flag of dir.
func (XFSQuota) RootInheritsProject(dir string) (uint32, bool, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, false, err
	}
	defer unix.Close(fd)
	attr, err := getFsxattr(fd)
	if err != nil {
		return 0, false, err
	}
	return attr.Projid, attr.Xflags&fsProjInherit != 0, nil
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
// A symlink inode is accepted only after its project id is proven.
func setProjectTree(dir string, projid uint32) error {
	if err := proveProjectSymlinks(dir, projid); err != nil {
		return err
	}
	if err := setProjectID(dir, projid); err != nil {
		return err
	}
	return setProjectEntries(dir, projid)
}

func setProjectEntries(dir string, projid uint32) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if err := setProjectTree(path, projid); err != nil {
				return err
			}
		case unix.S_IFLNK:
			if err := proveSymlinkProjid(path, st.Ino, projid); err != nil {
				return err
			}
		default:
			if err := setProjectFile(path, projid); err != nil {
				return err
			}
		}
	}
	return nil
}

// proveProjectSymlinks walks dir without following links and without changing
// project ids. A symlink whose inode project id cannot be read, or does not
// match, fails closed.
func proveProjectSymlinks(dir string, projid uint32) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if err := proveProjectSymlinks(path, projid); err != nil {
				return err
			}
		case unix.S_IFLNK:
			if err := proveSymlinkProjid(path, st.Ino, projid); err != nil {
				return err
			}
		}
	}
	return nil
}

func treeHasSymlink(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return false, err
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			found, err := treeHasSymlink(path)
			if err != nil || found {
				return found, err
			}
		case unix.S_IFLNK:
			return true, nil
		}
	}
	return false, nil
}

func proveSymlinkProjid(path string, ino uint64, projid uint32) error {
	got, err := symlinkProjid(path, ino)
	if err != nil {
		return fmt.Errorf("symlink project id unproven: %w", err)
	}
	if got != projid {
		return fmt.Errorf("symlink project id %d, want %d: %w", got, projid, ErrRejected)
	}
	return nil
}

func symlinkProjid(path string, ino uint64) (uint32, error) {
	fd, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	last := ino
	var st xfsBstat
	var ocount int32
	req := xfsFsOpBulkReq{
		Lastip:  &last,
		Icount:  1,
		Ubuffer: unsafe.Pointer(&st),
		Ocount:  &ocount,
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(xfsIocFsBulkStatSingle), uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		return 0, errno
	}
	if ocount != 1 || st.Ino != ino {
		return 0, unix.EIO
	}
	return uint32(st.ProjidHi)<<16 | uint32(st.ProjidLo), nil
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
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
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
