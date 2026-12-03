package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/vansh5632/aic/internal/journal"
	"golang.org/x/sys/unix"
)

// Identity is the marker and payload recorded when a resource becomes READY.
type Identity struct {
	MarkerDev  int64
	MarkerIno  int64
	PayloadDev int64
	PayloadIno int64
}

// Host is the host-directory backend. It does not accept a caller path as a resource identity.
type Host struct {
	Root string
	UID  int
	GID  int
}

const markerName = "identity.marker"

// Publish builds staging/<id>, runs fill, and renames it onto resources/<id>.
// fill receives the staging directory. A nil fill creates an empty payload.
// A published tree whose marker already matches is returned unchanged.
func (h Host) Publish(id string, fill func(stage string) error) (Identity, error) {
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
	if err := chownPayload(stagefd, h.UID, h.GID); err != nil {
		unix.Close(stagefd)
		_ = removeChild(root, "staging", id)
		return Identity{}, fmt.Errorf("%w: %s", ErrDefinitive, err)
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

type published struct {
	id Identity
	ok bool
}

func (h Host) readPublished(root int, id string) (published, error) {
	resources, err := openChildDir(root, "resources")
	if err != nil {
		return published{}, err
	}
	defer unix.Close(resources)
	dir, err := openAt(resources, id, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return published{}, nil
		}
		return published{}, err
	}
	defer unix.Close(dir)
	body, dev, ino, err := readMarker(dir)
	if err != nil {
		return published{}, ErrIdentity
	}
	if body != id+"\n" {
		return published{}, ErrIdentity
	}
	payload, err := openAt(dir, "payload", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return published{}, ErrIdentity
	}
	defer unix.Close(payload)
	var st unix.Stat_t
	if err := unix.Fstat(payload, &st); err != nil {
		return published{}, err
	}
	pdev, pino, err := identOf(st)
	if err != nil {
		return published{}, err
	}
	return published{id: Identity{MarkerDev: dev, MarkerIno: ino, PayloadDev: pdev, PayloadIno: pino}, ok: true}, nil
}

// InspectPublished reports whether resources/<id> is present and matches id.
// It does not create a directory.
func (h Host) InspectPublished(id string) (Identity, bool, error) {
	root, err := openDir(h.Root)
	if err != nil {
		return Identity{}, false, err
	}
	defer unix.Close(root)
	got, err := h.readPublished(root, id)
	if errors.Is(err, ErrIdentity) {
		return Identity{}, false, ErrIdentity
	}
	if err != nil {
		return Identity{}, false, err
	}
	return got.id, got.ok, nil
}

// Quarantine moves a verified resources/<id> to quarantine/<opID>.
func (h Host) Quarantine(id, opID string, markerDev, markerIno int64) error {
	root, err := openDir(h.Root)
	if err != nil {
		return err
	}
	defer unix.Close(root)
	got, err := h.readPublished(root, id)
	if err != nil {
		return err
	}
	if !got.ok {
		return ErrIdentity
	}
	if got.id.MarkerDev != markerDev || got.id.MarkerIno != markerIno {
		return ErrIdentity
	}
	resources, err := openChildDir(root, "resources")
	if err != nil {
		return err
	}
	defer unix.Close(resources)
	quarantine, err := openChildDir(root, "quarantine")
	if err != nil {
		return err
	}
	defer unix.Close(quarantine)
	if err := unix.Renameat2(resources, id, quarantine, opID, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("quarantine %s: %w", id, err)
	}
	if err := syncFD(quarantine); err != nil {
		return err
	}
	return journal.Hit("after_quarantine_rename")
}

// Purge deletes quarantine/<opID> without following symlinks or crossing mounts.
func (h Host) Purge(opID string) error {
	root, err := openDir(h.Root)
	if err != nil {
		return err
	}
	defer unix.Close(root)
	parent, err := openChildDir(root, "quarantine")
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	dir, err := openAt(parent, opID, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if err := purgeFD(dir); err != nil {
		unix.Close(dir)
		return err
	}
	unix.Close(dir)
	if err := unix.Unlinkat(parent, opID, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return syncFD(parent)
}

// Chown changes the payload owner without following symlinks and without touching the marker.
func (h Host) Chown(id string, uid, gid int) error {
	root, err := openDir(h.Root)
	if err != nil {
		return err
	}
	defer unix.Close(root)
	got, err := h.readPublished(root, id)
	if err != nil {
		return err
	}
	if !got.ok {
		return ErrIdentity
	}
	resources, err := openChildDir(root, "resources")
	if err != nil {
		return err
	}
	defer unix.Close(resources)
	dir, err := openAt(resources, id, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	return chownPayload(dir, uid, gid)
}

// QuarantineExists reports whether quarantine/<opID> is still present.
func (h Host) QuarantineExists(opID string) (bool, error) {
	root, err := openDir(h.Root)
	if err != nil {
		return false, err
	}
	defer unix.Close(root)
	parent, err := openChildDir(root, "quarantine")
	if err != nil {
		return false, err
	}
	defer unix.Close(parent)
	fd, err := openAt(parent, opID, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		return false, err
	}
	unix.Close(fd)
	return true, nil
}

func writeMarker(dirfd int, id string) error {
	fd, err := unix.Openat(dirfd, markerName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("%w: marker: %s", ErrDefinitive, err)
	}
	defer unix.Close(fd)
	if _, err := unix.Write(fd, []byte(id+"\n")); err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	return syncFD(fd)
}

func readMarker(dirfd int) (string, int64, int64, error) {
	fd, err := openAt(dirfd, markerName, unix.O_RDONLY)
	if err != nil {
		return "", 0, 0, err
	}
	defer unix.Close(fd)
	buf := make([]byte, 128)
	n, err := unix.Read(fd, buf)
	if err != nil {
		return "", 0, 0, err
	}
	body := buf[:n]
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return "", 0, 0, err
	}
	dev, ino, err := identOf(st)
	if err != nil {
		return "", 0, 0, err
	}
	return string(body), dev, ino, nil
}

func identOf(st unix.Stat_t) (int64, int64, error) {
	if st.Dev > uint64(^uint64(0)>>1) || st.Ino > uint64(^uint64(0)>>1) {
		return 0, 0, fmt.Errorf("identity does not fit")
	}
	return int64(st.Dev), int64(st.Ino), nil
}

func openDir(path string) (int, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", path, err)
	}
	return fd, nil
}

func openChildDir(dirfd int, name string) (int, error) {
	return openAt(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY)
}

func openAt(dirfd int, name string, flags int) (int, error) {
	how := &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV,
	}
	fd, err := unix.Openat2(dirfd, name, how)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", name, err)
	}
	return fd, nil
}

func syncFD(fd int) error {
	if err := journal.Hit("fsync_error"); err != nil {
		return fmt.Errorf("fsync: %w", err)
	}
	return unix.Fsync(fd)
}

func removeChild(root int, parent, name string) error {
	dir, err := openChildDir(root, parent)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	fd, err := openAt(dir, name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if err := purgeFD(fd); err != nil {
		unix.Close(fd)
		return err
	}
	unix.Close(fd)
	if err := unix.Unlinkat(dir, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

func purgeFD(dirfd int) error {
	dup, err := unix.Dup(dirfd)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(dup), "dir")
	names, err := file.Readdirnames(-1)
	file.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." || name == "" || filepath.Base(name) != name {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			child, err := openAt(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return err
			}
			err = purgeFD(child)
			unix.Close(child)
			if err != nil {
				return err
			}
			if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil {
				return err
			}
		} else if err := unix.Unlinkat(dirfd, name, 0); err != nil {
			return err
		}
		if err := journal.Hit("mid_purge"); err != nil {
			return err
		}
	}
	return nil
}

func syncTree(dirfd int) error {
	return syncTreeAt(dirfd, ".")
}

func syncTreeAt(dirfd int, rel string) error {
	dup, err := unix.Dup(dirfd)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(dup), "dir")
	names, err := file.Readdirnames(-1)
	file.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." || filepath.Base(name) != name {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("stat %s: %w", rel+"/"+name, err)
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			child, err := openAt(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return fmt.Errorf("directory %s: %w", name, err)
			}
			err = syncTreeAt(child, rel+"/"+name)
			if err == nil {
				err = syncFD(child)
			}
			unix.Close(child)
			if err != nil {
				return err
			}
		case unix.S_IFREG:
			fd, err := openAt(dirfd, name, unix.O_RDONLY)
			if err != nil {
				return fmt.Errorf("file %s: %w", name, err)
			}
			err = syncFD(fd)
			unix.Close(fd)
			if err != nil {
				return err
			}
		}
	}
	return syncFD(dirfd)
}

func chownPayload(dirfd, uid, gid int) error {
	payload, err := openAt(dirfd, "payload", unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return err
	}
	defer unix.Close(payload)
	if err := unix.Fchown(payload, uid, gid); err != nil {
		return err
	}
	return chownTree(payload, uid, gid)
}

func chownTree(dirfd, uid, gid int) error {
	dup, err := unix.Dup(dirfd)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(dup), "dir")
	names, err := file.Readdirnames(-1)
	file.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." || filepath.Base(name) != name {
			continue
		}
		if err := unix.Fchownat(dirfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			child, err := openAt(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return err
			}
			err = chownTree(child, uid, gid)
			unix.Close(child)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
