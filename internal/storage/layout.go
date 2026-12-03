package storage

import (
	"fmt"
	"os"
	"syscall"
)

// PrepareRoots creates the storage root layout and checks ownership, mode, and the import root.
// The root is mode 0700 and owned by the uid of this process. The lab service runs as root.
func PrepareRoots(storageRoot, importRoot string) error {
	if storageRoot == "" || importRoot == "" {
		return fmt.Errorf("storage root and import root are required")
	}
	if err := os.MkdirAll(storageRoot, 0o700); err != nil {
		return fmt.Errorf("storage root: %w", err)
	}
	if err := os.Chmod(storageRoot, 0o700); err != nil {
		return fmt.Errorf("chmod storage root: %w", err)
	}
	info, err := os.Stat(storageRoot)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("storage root %s must be a directory mode 0700", storageRoot)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("storage root has no owner")
	}
	if stat.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("storage root owner %d, daemon uid %d", stat.Uid, os.Getuid())
	}
	for _, name := range []string{"resources", "staging", "quarantine"} {
		dir := storageRoot + "/" + name
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
		sub, err := os.Stat(dir)
		if err != nil {
			return err
		}
		subStat := sub.Sys().(*syscall.Stat_t)
		if subStat.Dev != stat.Dev {
			return fmt.Errorf("%s is on a different filesystem from the storage root", name)
		}
	}
	imp, err := os.Stat(importRoot)
	if err != nil {
		return fmt.Errorf("import root: %w", err)
	}
	if !imp.IsDir() {
		return fmt.Errorf("import root %s is not a directory", importRoot)
	}
	if RootsOverlap(storageRoot, importRoot) {
		return fmt.Errorf("import root overlaps the storage root")
	}
	return nil
}
