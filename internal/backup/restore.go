package backup

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	backupv1 "github.com/vansh5632/aic/gen/go/backup/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// RestoreInput is the offline restore target and the host mapping.
type RestoreInput struct {
	From        string
	DB          string
	Migrations  string
	StorageRoot string
	CADir       string
	Socket      string
	Remap       storage.OwnerMap
	UIDBase     uint32
	GIDBase     uint32
	IDCount     uint32
}

// Restore verifies an export and publishes it onto a clean target.
func Restore(ctx context.Context, in RestoreInput) error {
	if err := targetClean(in); err != nil {
		return err
	}
	man, err := Verify(in.From)
	if err != nil {
		return err
	}
	if err := knownMigrations(man, in.Migrations); err != nil {
		return err
	}
	srcOwners := ownerMap(man.GetOwnership())
	if srcOwners.Enabled != in.Remap.Enabled {
		return fmt.Errorf("user-namespace remapping differs between the export and this host: %w", ErrRejected)
	}
	inspect, cleanup, err := openExportCopy(in)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := inventoryMatch(ctx, inspect, man); err != nil {
		return err
	}
	if err := checkAppliedMigrations(ctx, inspect, in.Migrations); err != nil {
		return err
	}
	if err := checkProjectRange(ctx, inspect, in); err != nil {
		return err
	}
	if err := checkProjectIDs(ctx, inspect, in.StorageRoot); err != nil {
		return err
	}
	if err := prepareStorage(in.StorageRoot); err != nil {
		return err
	}
	reservations, err := inspect.Queries().ListChargedStorageReservations(ctx)
	if err != nil {
		return err
	}
	quotaByResource := map[string]sqlcgen.StorageQuotaReservation{}
	for _, row := range reservations {
		quotaByResource[row.ResourceID] = row
	}
	host := storage.Host{Root: in.StorageRoot}
	for _, res := range man.GetResources() {
		entries, err := readFileList(filepath.Join(in.From, res.GetFileList()))
		if err != nil {
			return err
		}
		row, err := inspect.Queries().GetStorageResource(ctx, res.GetId())
		if err != nil {
			return err
		}
		uid, gid, err := storage.MapOwner(uint32(row.OwnerUid), uint32(row.OwnerGid), srcOwners, in.Remap)
		if err != nil {
			return err
		}
		src := filepath.Join(in.From, "resources", res.GetId(), "payload")
		quota, hasQuota := quotaByResource[res.GetId()]
		_, err = host.PublishExact(res.GetId(), func(stage string) error {
			payload := filepath.Join(stage, "payload")
			if err := os.MkdirAll(payload, 0o700); err != nil {
				return err
			}
			if hasQuota {
				if err := (storage.XFSQuota{}).SetProject(payload, uint32(quota.XfsProjid), storage.QuotaLimit{
					Bytes: uint64(quota.ByteQuota), Inodes: uint64(quota.InodeQuota),
				}); err != nil {
					return err
				}
			}
			if err := storage.RestorePayload(src, payload, entries, srcOwners, in.Remap); err != nil {
				return err
			}
			// The payload root is not in the file list. The job enters it as
			// the resource owner, so restore has to set that directory owner.
			return os.Lchown(payload, int(uid), int(gid))
		})
		if err != nil {
			return err
		}
		if err := journal.Hit("mid_restore_payload"); err != nil {
			return err
		}
	}
	private := in.DB + ".restoring"
	if err := copyFile(filepath.Join(in.From, "aic.db"), private); err != nil {
		return err
	}
	db, err := store.Open(private, in.Migrations)
	if err != nil {
		return err
	}
	if err := rewrite(ctx, db, in, man, host); err != nil {
		_ = db.Close()
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	if err := store.SealCopy(private); err != nil {
		return err
	}
	if err := journal.Hit("before_restore_db_publish"); err != nil {
		return err
	}
	if err := os.Rename(private, in.DB); err != nil {
		return err
	}
	_ = os.Remove(private + "-wal")
	_ = os.Remove(private + "-shm")
	return syncDir(filepath.Dir(in.DB))
}

func targetClean(in RestoreInput) error {
	for _, path := range []string{in.DB, in.DB + "-wal", in.DB + "-shm", in.DB + ".restoring"} {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("target %s is not clean: %w", path, ErrRejected)
		}
	}
	entries, err := os.ReadDir(filepath.Join(in.StorageRoot, "resources"))
	if err == nil && len(entries) > 0 {
		return fmt.Errorf("storage root already has resources: %w", ErrRejected)
	}
	if in.CADir != "" {
		if _, err := os.Stat(filepath.Join(in.CADir, "ca.crt")); err == nil {
			return fmt.Errorf("certificate authority already exists: %w", ErrRejected)
		}
	}
	if in.Socket != "" {
		conn, err := net.DialTimeout("unix", in.Socket, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return fmt.Errorf("a daemon is answering on %s: %w", in.Socket, ErrRejected)
		}
	}
	return nil
}

func knownMigrations(man *backupv1.Manifest, dir string) error {
	for _, name := range man.GetSchemaMigrations() {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("unknown migration %s: %w", name, ErrRejected)
		}
	}
	return nil
}

func checkAppliedMigrations(ctx context.Context, db *store.DB, dir string) error {
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return err
	}
	for _, name := range applied {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("unknown migration %s: %w", name, ErrRejected)
		}
	}
	return nil
}

func ownerMap(m *backupv1.OwnershipMapping) storage.OwnerMap {
	if m == nil {
		return storage.OwnerMap{}
	}
	return storage.OwnerMap{
		Enabled: m.GetRemapEnabled(), SubuidStart: m.GetSubuidStart(), SubuidCount: m.GetSubuidCount(),
		SubgidStart: m.GetSubgidStart(), SubgidCount: m.GetSubgidCount(),
	}
}

func openExportCopy(in RestoreInput) (*store.DB, func(), error) {
	dir, err := os.MkdirTemp("", "aic-restore-check-")
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, "aic.db")
	if err := copyFile(filepath.Join(in.From, "aic.db"), path); err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	db, err := store.Open(path, in.Migrations)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, err
	}
	return db, func() {
		_ = db.Close()
		_ = os.RemoveAll(dir)
	}, nil
}

func checkProjectRange(ctx context.Context, db *store.DB, in RestoreInput) error {
	rows, err := db.Queries().ListProjects(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.ProjectUid == nil || row.ProjectGid == nil {
			continue
		}
		if !idFits(*row.ProjectUid, in.UIDBase, in.IDCount) || !idFits(*row.ProjectGid, in.GIDBase, in.IDCount) {
			return fmt.Errorf("project %s identity does not fit the target range: %w", row.ID, ErrRejected)
		}
	}
	return nil
}

func idFits(id int64, base, count uint32) bool {
	if id < 0 {
		return false
	}
	return uint32(id) >= base && uint32(id) < base+count
}

func checkProjectIDs(ctx context.Context, db *store.DB, storageRoot string) error {
	if err := os.MkdirAll(storageRoot, 0o700); err != nil {
		return err
	}
	rows, err := db.Queries().ListStorageResources(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.XfsProjid == nil {
			continue
		}
		used, err := storage.ProjectInUse(storageRoot, uint32(*row.XfsProjid))
		if err != nil {
			continue
		}
		if used {
			return fmt.Errorf("project id %d is already used: %w", *row.XfsProjid, ErrRejected)
		}
	}
	return nil
}

func rewrite(ctx context.Context, db *store.DB, in RestoreInput, man *backupv1.Manifest, host storage.Host) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	srcOwners := ownerMap(man.GetOwnership())
	return db.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if _, err := q.OpenMaintenanceBarrier(ctx, now); err != nil {
			return err
		}
		exportID := man.GetExportId()
		if _, err := q.SetRestorePending(ctx, sqlcgen.SetRestorePendingParams{ExportID: &exportID, UpdatedAt: now}); err != nil {
			return err
		}
		state, err := q.GetInstallationState(ctx)
		if err != nil {
			return err
		}
		next := state.InstallationEpoch + 1
		if _, err := q.UpdateInstallationEpoch(ctx, sqlcgen.UpdateInstallationEpochParams{
			InstallationEpoch: next, UpdatedAt: now, InstallationEpoch_2: next,
		}); err != nil {
			return err
		}
		if err := q.StopDesiredRunning(ctx); err != nil {
			return err
		}
		rows, err := q.ListStorageResources(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.State != "READY" {
				continue
			}
			ident, ok, err := host.InspectPublished(row.ID)
			if err != nil || !ok {
				return fmt.Errorf("published resource %s: %v", row.ID, err)
			}
			uid, gid, err := storage.MapOwner(uint32(row.OwnerUid), uint32(row.OwnerGid), srcOwners, in.Remap)
			if err != nil {
				return err
			}
			dev, ino := ident.MarkerDev, ident.MarkerIno
			pdev, pino := ident.PayloadDev, ident.PayloadIno
			ou, og := int64(uid), int64(gid)
			if _, err := q.RewriteRestoredResource(ctx, sqlcgen.RewriteRestoredResourceParams{
				IdentityDev: &dev, IdentityIno: &ino, PayloadDev: &pdev, PayloadIno: &pino,
				OwnerUid: ou, OwnerGid: og, ID: row.ID,
			}); err != nil {
				return err
			}
		}
		row, err := q.GetBackupExport(ctx, man.GetExportId())
		if err != nil {
			return err
		}
		if row.State == "CAPTURING" {
			if _, err := q.UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
				State: "VERIFYING", UpdatedAt: now, ID: row.ID, State_2: "CAPTURING",
			}); err != nil {
				return err
			}
			row.State = "VERIFYING"
		}
		if row.State == "VERIFYING" {
			if _, err := q.FinishBackupExport(ctx, sqlcgen.FinishBackupExportParams{
				State: "AVAILABLE", UpdatedAt: now, FinishedAt: &now,
				FileCount: man.GetFileCount(), ByteCount: man.GetByteCount(),
				ID: row.ID, State_2: "VERIFYING",
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func prepareStorage(root string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return err
	}
	for _, name := range []string{"resources", "staging", "quarantine"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dest string) error {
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

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
