package storage

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	backupv1 "github.com/vansh5632/aic/gen/go/backup/v1"
	"golang.org/x/sys/unix"
)

// WalkPayload records every payload entry without following links.
func WalkPayload(root string) ([]*backupv1.FileEntry, error) {
	var entries []*backupv1.FileEntry
	seen := map[uint64][]byte{}
	nlink := map[uint64]uint64{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return err
		}
		entry := &backupv1.FileEntry{
			Path:      []byte(rel),
			Mode:      uint32(st.Mode),
			Uid:       st.Uid,
			Gid:       st.Gid,
			Size:      st.Size,
			MtimeSec:  st.Mtim.Sec,
			MtimeNsec: int32(st.Mtim.Nsec),
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			entry.Type = "DIR"
		case unix.S_IFLNK:
			entry.Type = "SYMLINK"
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			entry.SymlinkTarget = []byte(target)
		case unix.S_IFSOCK:
			entry.Type = "SOCKET"
		case unix.S_IFREG:
			if st.Nlink > 1 {
				if first, ok := seen[st.Ino]; ok {
					entry.Type = "HARDLINK"
					entry.HardlinkTarget = append([]byte(nil), first...)
					nlink[st.Ino]++
					break
				}
				seen[st.Ino] = []byte(rel)
				nlink[st.Ino] = 1
			}
			entry.Type = "FILE"
			sum, size, err := hashFile(path, st)
			if err != nil {
				return err
			}
			entry.Sha256 = sum
			entry.Size = size
		case unix.S_IFIFO:
			return fmt.Errorf("FIFO %s blocks the export", rel)
		default:
			return fmt.Errorf("device %s blocks the export", rel)
		}
		attrs, err := userXattrs(path)
		if err != nil {
			return err
		}
		entry.Xattrs = attrs
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for ino, count := range nlink {
		var st unix.Stat_t
		// Recheck nlink from the first recorded path.
		for _, entry := range entries {
			if entry.Type == "FILE" && string(entry.Path) == string(seen[ino]) {
				if err := unix.Lstat(filepath.Join(root, string(entry.Path)), &st); err != nil {
					return nil, err
				}
				if uint64(st.Nlink) != count {
					return nil, fmt.Errorf("hard link %s leaves the resource", entry.Path)
				}
			}
		}
	}
	return entries, nil
}

// CopyPayload copies a walked payload into dest. Sockets are listed and not copied.
func CopyPayload(src, dest string, entries []*backupv1.FileEntry) error {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	for _, entry := range entries {
		target := filepath.Join(dest, string(entry.Path))
		switch entry.Type {
		case "DIR":
			if err := os.Mkdir(target, 0o700); err != nil && !os.IsExist(err) {
				return err
			}
		case "FILE":
			if err := copyRegular(filepath.Join(src, string(entry.Path)), target); err != nil {
				return err
			}
		case "HARDLINK":
			if err := os.Link(filepath.Join(dest, string(entry.HardlinkTarget)), target); err != nil {
				return err
			}
		case "SYMLINK":
			if err := os.Symlink(string(entry.SymlinkTarget), target); err != nil {
				return err
			}
		case "SOCKET":
			continue
		default:
			return fmt.Errorf("entry type %s", entry.Type)
		}
	}
	return nil
}

func hashFile(path string, before unix.Stat_t) ([]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return nil, 0, err
	}
	var after unix.Stat_t
	if err := unix.Lstat(path, &after); err != nil {
		return nil, 0, err
	}
	if before.Ino != after.Ino || before.Size != after.Size || before.Mtim != after.Mtim || before.Mode != after.Mode {
		return nil, 0, fmt.Errorf("%s changed during the copy", path)
	}
	return h.Sum(nil), n, nil
}

func copyRegular(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func userXattrs(path string) ([]*backupv1.Xattr, error) {
	sz, err := unix.Llistxattr(path, nil)
	if err != nil {
		if err == unix.ENOTSUP {
			return nil, nil
		}
		return nil, err
	}
	if sz == 0 {
		return nil, nil
	}
	buf := make([]byte, sz)
	sz, err = unix.Llistxattr(path, buf)
	if err != nil {
		return nil, err
	}
	var out []*backupv1.Xattr
	for _, name := range strings.Split(string(buf[:sz]), "\x00") {
		if name == "" {
			continue
		}
		if !strings.HasPrefix(name, "user.") {
			return nil, fmt.Errorf("extended attribute %s on %s blocks the export", name, path)
		}
		vsz, err := unix.Lgetxattr(path, name, nil)
		if err != nil {
			return nil, err
		}
		val := make([]byte, vsz)
		if vsz > 0 {
			if _, err := unix.Lgetxattr(path, name, val); err != nil {
				return nil, err
			}
		}
		out = append(out, &backupv1.Xattr{Name: []byte(name), Value: val})
	}
	return out, nil
}
