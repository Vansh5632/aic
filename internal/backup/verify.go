package backup

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	backupv1 "github.com/vansh5632/aic/gen/go/backup/v1"
	"github.com/vansh5632/aic/internal/store"
	"google.golang.org/protobuf/encoding/protojson"
)

// Verify reads an export directory back and checks every checksum.
func Verify(dir string) (*backupv1.Manifest, error) {
	man, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	if man.GetFormatVersion() != formatVersion {
		return nil, fmt.Errorf("format version %d: %w", man.GetFormatVersion(), ErrRejected)
	}
	sum, _, err := fileSHA(filepath.Join(dir, "aic.db"))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(sum, man.GetDbSha256()) {
		return nil, fmt.Errorf("database checksum: %w", ErrRejected)
	}
	if err := checkSQLite(filepath.Join(dir, "aic.db")); err != nil {
		return nil, err
	}
	if err := checkResourceDirs(dir, man); err != nil {
		return nil, err
	}
	for _, res := range man.GetResources() {
		listPath := filepath.Join(dir, res.GetFileList())
		got, _, err := fileSHA(listPath)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(got, res.GetFileListSha256()) {
			return nil, fmt.Errorf("file list %s: %w", res.GetId(), ErrRejected)
		}
		entries, err := readFileList(listPath)
		if err != nil {
			return nil, err
		}
		payload := filepath.Join(dir, "resources", res.GetId(), "payload")
		if err := checkPayload(payload, entries); err != nil {
			return nil, err
		}
	}
	return man, nil
}

func checkResourceDirs(dir string, man *backupv1.Manifest) error {
	known := map[string]bool{}
	for _, res := range man.GetResources() {
		known[res.GetId()] = true
	}
	entries, err := os.ReadDir(filepath.Join(dir, "resources"))
	if err != nil {
		if os.IsNotExist(err) && len(known) == 0 {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !known[entry.Name()] {
			return fmt.Errorf("extra resource %s: %w", entry.Name(), ErrRejected)
		}
	}
	return nil
}

func checkSQLite(path string) error {
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("integrity_check %s: %w", integrity, ErrRejected)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("foreign_key_check failed: %w", ErrRejected)
	}
	return rows.Err()
}

func readFileList(path string) ([]*backupv1.FileEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []*backupv1.FileEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var entry backupv1.FileEntry
		if err := protojson.Unmarshal(sc.Bytes(), &entry); err != nil {
			return nil, err
		}
		out = append(out, &entry)
	}
	return out, sc.Err()
}

func checkPayload(payload string, recorded []*backupv1.FileEntry) error {
	for _, entry := range recorded {
		path := filepath.Join(payload, string(entry.Path))
		switch entry.Type {
		case "FILE":
			sum, _, err := fileSHA(path)
			if err != nil {
				return err
			}
			if !bytes.Equal(sum, entry.Sha256) {
				return fmt.Errorf("payload file %s: %w", entry.Path, ErrRejected)
			}
		case "DIR", "SYMLINK", "HARDLINK":
			if _, err := os.Lstat(path); err != nil {
				return err
			}
		case "SOCKET":
			// Listed and not copied.
		default:
			return fmt.Errorf("entry type %s: %w", entry.Type, ErrRejected)
		}
	}
	return nil
}

func inventoryMatch(ctx context.Context, db *store.DB, man *backupv1.Manifest) error {
	rows, err := db.Queries().ListStorageResources(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, res := range man.GetResources() {
		seen[res.GetId()] = true
	}
	for _, omit := range man.GetOmissions() {
		seen[omit.GetResourceId()] = true
	}
	inDB := map[string]string{}
	for _, row := range rows {
		inDB[row.ID] = row.State
		if row.State == "PURGED" || row.State == "PROVISION_FAILED" {
			continue
		}
		if !seen[row.ID] {
			return fmt.Errorf("resource %s is missing from the export: %w", row.ID, ErrRejected)
		}
	}
	for _, res := range man.GetResources() {
		state, ok := inDB[res.GetId()]
		if !ok {
			return fmt.Errorf("export resource %s is not in the database: %w", res.GetId(), ErrRejected)
		}
		if state != "READY" {
			return fmt.Errorf("export resource %s is %s: %w", res.GetId(), state, ErrRejected)
		}
	}
	for _, omit := range man.GetOmissions() {
		if _, ok := inDB[omit.GetResourceId()]; !ok {
			return fmt.Errorf("omission %s is not in the database: %w", omit.GetResourceId(), ErrRejected)
		}
	}
	return nil
}
