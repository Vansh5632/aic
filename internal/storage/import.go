package storage

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Import copies a directory from beneath importRoot into dest, which is created.
// Devices, FIFOs, and sockets are rejected. Symlinks are copied and not followed.
func Import(importRoot, src, dest string) error {
	root, err := filepath.Abs(importRoot)
	if err != nil {
		return err
	}
	from, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, from)
	if err != nil || rel == ".." || len(rel) >= 2 && rel[:2] == ".." || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: import path is outside the import root", ErrDefinitive)
	}
	parent, err := openDir(root)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	defer unix.Close(parent)
	srcfd, err := walkOpen(parent, rel)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	defer unix.Close(srcfd)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	dstfd, err := openDir(dest)
	if err != nil {
		return err
	}
	defer unix.Close(dstfd)
	return copyTree(srcfd, dstfd)
}

func walkOpen(dirfd int, rel string) (int, error) {
	if rel == "." {
		return unix.Dup(dirfd)
	}
	var current = dirfd
	owned := false
	for _, part := range splitRel(rel) {
		next, err := openAt(current, part, unix.O_RDONLY|unix.O_DIRECTORY)
		if owned {
			unix.Close(current)
		}
		if err != nil {
			return -1, err
		}
		current = next
		owned = true
	}
	return current, nil
}

func splitRel(rel string) []string {
	var parts []string
	for _, part := range filepath.SplitList(rel) {
		_ = part
	}
	rest := rel
	for rest != "" && rest != "." {
		part := rest
		if i := indexSep(rest); i >= 0 {
			part = rest[:i]
			rest = rest[i+1:]
		} else {
			rest = ""
		}
		if part == "" || part == "." {
			continue
		}
		if part == ".." || filepath.Base(part) != part {
			return []string{".."}
		}
		parts = append(parts, part)
	}
	return parts
}

func indexSep(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return i
		}
	}
	return -1
}

func copyTree(srcfd, dstfd int) error {
	dup, err := unix.Dup(srcfd)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(dup), "src")
	names, err := file.Readdirnames(-1)
	file.Close()
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	for _, name := range names {
		if name == "." || name == ".." || name == "" || filepath.Base(name) != name {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(srcfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("%w: %s", ErrDefinitive, err)
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if err := unix.Mkdirat(dstfd, name, 0o755); err != nil {
				return fmt.Errorf("%w: %s", ErrDefinitive, err)
			}
			childSrc, err := openAt(srcfd, name, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrDefinitive, err)
			}
			childDst, err := openAt(dstfd, name, unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				unix.Close(childSrc)
				return fmt.Errorf("%w: %s", ErrDefinitive, err)
			}
			err = copyTree(childSrc, childDst)
			unix.Close(childSrc)
			unix.Close(childDst)
			if err != nil {
				return err
			}
		case unix.S_IFREG:
			if err := copyFile(srcfd, dstfd, name, st.Mode); err != nil {
				return err
			}
		case unix.S_IFLNK:
			buf := make([]byte, st.Size+1)
			n, err := unix.Readlinkat(srcfd, name, buf)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrDefinitive, err)
			}
			if err := unix.Symlinkat(string(buf[:n]), dstfd, name); err != nil {
				return fmt.Errorf("%w: %s", ErrDefinitive, err)
			}
		default:
			return fmt.Errorf("%w: %s is not a regular file, directory, or symlink", ErrDefinitive, name)
		}
	}
	return nil
}

func copyFile(srcfd, dstfd int, name string, mode uint32) error {
	in, err := openAt(srcfd, name, unix.O_RDONLY)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	defer unix.Close(in)
	perm := mode & 0o777
	if perm == 0 {
		perm = 0o644
	}
	out, err := unix.Openat(dstfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, perm)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	defer unix.Close(out)
	src := os.NewFile(uintptr(dupFD(in)), name)
	defer src.Close()
	dst := os.NewFile(uintptr(dupFD(out)), name)
	defer dst.Close()
	if _, err := io.Copy(dst, src); err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	return nil
}

func dupFD(fd int) int {
	next, err := unix.Dup(fd)
	if err != nil {
		return fd
	}
	return next
}
