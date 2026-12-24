package storage

import (
	"fmt"
	"os"
	"path/filepath"

	backupv1 "github.com/vansh5632/aic/gen/go/backup/v1"
	"github.com/vansh5632/aic/internal/journal"
	"golang.org/x/sys/unix"
)

// OwnerMap is the subordinate range recorded with an export or configured on restore.
type OwnerMap struct {
	Enabled     bool
	SubuidStart uint32
	SubuidCount uint32
	SubgidStart uint32
	SubgidCount uint32
}

// MapOwner stores a container id when the owner sits in the source range,
// then maps that id into the target range. Any other owner is kept.
func MapOwner(uid, gid uint32, src, dst OwnerMap) (uint32, uint32, error) {
	if src.Enabled != dst.Enabled {
		return 0, 0, fmt.Errorf("user-namespace remapping differs between the export and this host")
	}
	if !src.Enabled {
		return uid, gid, nil
	}
	mappedUID, err := mapOne(uid, src.SubuidStart, src.SubuidCount, dst.SubuidStart, dst.SubuidCount)
	if err != nil {
		return 0, 0, err
	}
	mappedGID, err := mapOne(gid, src.SubgidStart, src.SubgidCount, dst.SubgidStart, dst.SubgidCount)
	if err != nil {
		return 0, 0, err
	}
	return mappedUID, mappedGID, nil
}

func mapOne(id, srcStart, srcCount, dstStart, dstCount uint32) (uint32, error) {
	if id < srcStart || id >= srcStart+srcCount {
		return id, nil
	}
	container := id - srcStart
	if container >= dstCount {
		return 0, fmt.Errorf("container id %d does not fit the target range", container)
	}
	return dstStart + container, nil
}

// PublishExact is Publish without the recursive chown. Restore writes the
// recorded owners itself.
func (h Host) PublishExact(id string, fill func(stage string) error) (Identity, error) {
	if id == "" || filepath.Base(id) != id {
		return Identity{}, fmt.Errorf("resource id %q", id)
	}
	root, err := openDir(h.Root)
	if err != nil {
		return Identity{}, err
	}
	defer unix.Close(root)
	existing, err := h.readPublished(root, id)
	if err != nil {
		return Identity{}, err
	}
	if existing.ok {
		return existing.id, nil
	}
	if err := removeChild(root, "staging", id); err != nil {
		return Identity{}, err
	}
	staging, err := openChildDir(root, "staging")
	if err != nil {
		return Identity{}, err
	}
	defer unix.Close(staging)
	if err := unix.Mkdirat(staging, id, 0o700); err != nil {
		return Identity{}, fmt.Errorf("mkdir staging: %w", err)
	}
	stagefd, err := openAt(staging, id, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		_ = removeChild(root, "staging", id)
		return Identity{}, fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	stagePath := filepath.Join(h.Root, "staging", id)
	if fill == nil {
		if err := unix.Mkdirat(stagefd, "payload", 0o755); err != nil {
			unix.Close(stagefd)
			_ = removeChild(root, "staging", id)
			return Identity{}, fmt.Errorf("%w: %s", ErrDefinitive, err)
		}
	} else if err := fill(stagePath); err != nil {
		unix.Close(stagefd)
		_ = removeChild(root, "staging", id)
		return Identity{}, err
	}
	if err := writeMarker(stagefd, id); err != nil {
		unix.Close(stagefd)
		_ = removeChild(root, "staging", id)
		return Identity{}, err
	}
	if err := syncTree(stagefd); err != nil {
		unix.Close(stagefd)
		_ = removeChild(root, "staging", id)
		return Identity{}, fmt.Errorf("sync staging: %w", err)
	}
	if err := syncFD(stagefd); err != nil {
		unix.Close(stagefd)
		_ = removeChild(root, "staging", id)
		return Identity{}, err
	}
	unix.Close(stagefd)
	if err := syncFD(staging); err != nil {
		return Identity{}, err
	}
	resources, err := openChildDir(root, "resources")
	if err != nil {
		return Identity{}, err
	}
	defer unix.Close(resources)
	if err := unix.Renameat2(staging, id, resources, id, unix.RENAME_NOREPLACE); err != nil {
		return Identity{}, fmt.Errorf("publish %s: %w", id, err)
	}
	if err := syncFD(resources); err != nil {
		return Identity{}, err
	}
	ident, err := h.readPublished(root, id)
	if err != nil {
		return Identity{}, err
	}
	if !ident.ok {
		return Identity{}, ErrIdentity
	}
	if err := journal.Hit("after_staging_publish"); err != nil {
		return ident.id, err
	}
	return ident.id, nil
}

// RestorePayload writes recorded entries into an empty payload directory.
// Owner is set before mode. src is the export payload the file bytes come from.
func RestorePayload(src, payload string, entries []*backupv1.FileEntry, from, to OwnerMap) error {
	if err := os.MkdirAll(payload, 0o700); err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(payload, string(entry.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		switch entry.Type {
		case "DIR":
			if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
				return err
			}
		case "FILE":
			if err := copyRegular(filepath.Join(src, string(entry.Path)), path); err != nil {
				return err
			}
		case "HARDLINK":
			if err := os.Link(filepath.Join(payload, string(entry.HardlinkTarget)), path); err != nil {
				return err
			}
		case "SYMLINK":
			if err := os.Symlink(string(entry.SymlinkTarget), path); err != nil {
				return err
			}
		case "SOCKET":
			if err := bindSocket(path); err != nil {
				return err
			}
		default:
			return fmt.Errorf("entry type %s", entry.Type)
		}
	}
	return applyRecorded(payload, entries, from, to)
}

// bindSocket creates a Unix socket inode. net.Listen unlinks that inode when
// the listener closes, so restore binds the socket directly.
func bindSocket(path string) error {
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Bind(fd, &unix.SockaddrUnix{Name: path})
}

func applyRecorded(payload string, entries []*backupv1.FileEntry, from, to OwnerMap) error {
	for _, entry := range entries {
		path := filepath.Join(payload, string(entry.Path))
		uid, gid, err := MapOwner(entry.Uid, entry.Gid, from, to)
		if err != nil {
			return err
		}
		if entry.Type != "SYMLINK" {
			if err := os.Lchown(path, int(uid), int(gid)); err != nil && !os.IsPermission(err) {
				return err
			}
		}
		if entry.Type != "SYMLINK" && entry.Type != "HARDLINK" {
			if err := os.Chmod(path, os.FileMode(entry.Mode)&os.ModePerm|fileModeBits(entry.Mode)); err != nil {
				return err
			}
		}
		for _, attr := range entry.Xattrs {
			if err := unix.Lsetxattr(path, string(attr.Name), attr.Value, 0); err != nil && err != unix.ENOTSUP {
				return err
			}
		}
		ts := []unix.Timespec{
			{Sec: entry.MtimeSec, Nsec: int64(entry.MtimeNsec)},
			{Sec: entry.MtimeSec, Nsec: int64(entry.MtimeNsec)},
		}
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, path, ts, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	return nil
}

func fileModeBits(mode uint32) os.FileMode {
	var out os.FileMode
	if mode&unix.S_ISUID != 0 {
		out |= os.ModeSetuid
	}
	if mode&unix.S_ISGID != 0 {
		out |= os.ModeSetgid
	}
	if mode&unix.S_ISVTX != 0 {
		out |= os.ModeSticky
	}
	return out
}
