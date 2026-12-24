// Package backup exports and restores one whole platform.
package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
)

const formatVersion = 1

var (
	ErrRejected = errors.New("rejected")
	ErrNotFound = errors.New("not found")
)

// Container is one Docker identity the export inspects.
type Container struct {
	ID        string
	Running   bool
	StartedAt string
}

// Docker lists and inspects labelled containers. The broker implements it.
type Docker interface {
	ListAIC(ctx context.Context) ([]Container, error)
	Inspect(ctx context.Context, id string) (Container, error)
}

// Config is the export destination and the source identity recorded in the manifest.
type Config struct {
	ExportRoot  string
	StorageRoot string
	ImportRoot  string
	Version     string
	Commit      string
	Remap       storage.OwnerMap
	RemapUser   string
	UIDBase     uint32
	GIDBase     uint32
	IDCount     uint32
	JobUID      uint32
	JobGID      uint32
}

// Service runs one export at a time.
type Service struct {
	DB     *store.DB
	Docker Docker
	Config Config
	Now    func() time.Time
	NewID  func() string

	mu      sync.Mutex
	running bool
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Service) id() string {
	if s.NewID != nil {
		return s.NewID()
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Service) stamp() string {
	return s.now().UTC().Format(time.RFC3339Nano)
}

// CheckExportRoot refuses a missing, overlapping, or same-filesystem export root.
func CheckExportRoot(exportRoot, storageRoot, importRoot string) error {
	if exportRoot == "" {
		return fmt.Errorf("export root is not set: %w", ErrRejected)
	}
	info, err := os.Stat(exportRoot)
	if err != nil {
		return fmt.Errorf("export root: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("export root must be a directory mode 0700: %w", ErrRejected)
	}
	if err := noOverlap(exportRoot, storageRoot); err != nil {
		return err
	}
	if importRoot != "" {
		if err := noOverlap(exportRoot, importRoot); err != nil {
			return err
		}
	}
	exportDev, err := deviceOf(exportRoot)
	if err != nil {
		return err
	}
	storageDev, err := deviceOf(storageRoot)
	if err != nil {
		return err
	}
	if exportDev == storageDev {
		return fmt.Errorf("export root is on the same filesystem as the storage root: %w", ErrRejected)
	}
	return nil
}

func noOverlap(a, b string) error {
	absA, err := filepath.Abs(a)
	if err != nil {
		return err
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		return err
	}
	if absA == absB || hasPrefixPath(absA, absB) || hasPrefixPath(absB, absA) {
		return fmt.Errorf("export root overlaps %s: %w", b, ErrRejected)
	}
	return nil
}

func hasPrefixPath(path, prefix string) bool {
	rel, err := filepath.Rel(prefix, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
