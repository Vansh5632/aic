package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	backupv1 "github.com/vansh5632/aic/gen/go/backup/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

// Create starts an export. It returns after the quiet check. The copy continues in the daemon.
func (s *Service) Create(ctx context.Context, name string, accept []string) (sqlcgen.BackupExport, error) {
	if err := validName(name); err != nil {
		return sqlcgen.BackupExport{}, err
	}
	closed, closedErr := s.DB.Closed(ctx)
	if closedErr != nil {
		return sqlcgen.BackupExport{}, closedErr
	}
	if closed {
		return sqlcgen.BackupExport{}, store.ErrMaintenance
	}
	if s.Config.ExportRoot == "" {
		return sqlcgen.BackupExport{}, fmt.Errorf("export root is not set: %w", ErrRejected)
	}
	dest := filepath.Join(s.Config.ExportRoot, name)
	if _, err := os.Stat(dest); err == nil {
		return sqlcgen.BackupExport{}, fmt.Errorf("export %s already exists: %w", name, ErrRejected)
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return sqlcgen.BackupExport{}, fmt.Errorf("an export is already running: %w", ErrRejected)
	}
	s.running = true
	s.mu.Unlock()

	id := s.id()
	now := s.stamp()
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: id, ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: name,
			Fingerprint: []byte(name), Payload: []byte(encodeAccept(accept)), State: "PENDING",
			OperationType: "BACKUP_EXPORT", TargetID: id, Revision: 1, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := q.InsertBackupExport(ctx, sqlcgen.InsertBackupExportParams{
			ID: id, Name: name, State: "CAPTURING", OperationID: id,
			AcceptMissing: encodeAccept(accept), CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		n, err := q.CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{ExportID: &id, UpdatedAt: now})
		if err != nil {
			return err
		}
		if n != 1 {
			return store.ErrMaintenance
		}
		return nil
	})
	if err != nil {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		return sqlcgen.BackupExport{}, err
	}
	if err := journal.Hit("after_barrier_commit"); err != nil {
		return sqlcgen.BackupExport{}, err
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		_ = s.fail(context.Background(), id, err)
		return sqlcgen.BackupExport{}, err
	}
	acceptMap := decodeAccept(encodeAccept(accept))
	if err := s.quiet(ctx, id, acceptMap); err != nil {
		_ = s.fail(context.Background(), id, err)
		return sqlcgen.BackupExport{}, err
	}
	before, err := snapshotContainers(ctx, s.Docker)
	if err != nil {
		_ = s.fail(context.Background(), id, err)
		return sqlcgen.BackupExport{}, err
	}
	row, err := s.DB.Queries().GetBackupExport(ctx, id)
	if err != nil {
		return sqlcgen.BackupExport{}, err
	}
	go s.finish(id, dest, acceptMap, before)
	return row, nil
}

func (s *Service) finish(id, dest string, accept map[string]bool, before map[string]string) {
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	ctx := context.Background()
	if err := s.copyAll(ctx, id, dest, accept, before); err != nil {
		if err == journal.ErrCrashed {
			return
		}
		_ = s.fail(ctx, id, err)
	}
}

func (s *Service) copyAll(ctx context.Context, id, dest string, accept map[string]bool, before map[string]string) error {
	started := s.stamp()
	if err := s.DB.BackupTo(ctx, filepath.Join(dest, "aic.db")); err != nil {
		return err
	}
	if err := journal.Hit("after_backup_db_copy"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dest, "files"), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dest, "resources"), 0o700); err != nil {
		return err
	}
	resources, err := s.DB.Queries().ListStorageResources(ctx)
	if err != nil {
		return err
	}
	var records []*backupv1.ResourceRecord
	var omissions []*backupv1.Omission
	var files, bytes int64
	copied := 0
	for _, res := range resources {
		switch res.State {
		case "PURGED", "PROVISION_FAILED":
			omissions = append(omissions, &backupv1.Omission{ResourceId: res.ID, Reason: res.State})
			continue
		case "RECOVERY_REQUIRED":
			if accept[res.ID] {
				omissions = append(omissions, &backupv1.Omission{ResourceId: res.ID, Reason: "RECOVERY_REQUIRED"})
				continue
			}
			return fmt.Errorf("resource %s is RECOVERY_REQUIRED: %w", res.ID, ErrRejected)
		case "READY":
		default:
			return fmt.Errorf("resource %s is %s: %w", res.ID, res.State, ErrRejected)
		}
		payload := filepath.Join(s.Config.StorageRoot, "resources", res.ID, "payload")
		entries, err := storage.WalkPayload(payload)
		if err != nil {
			return err
		}
		listRel := filepath.ToSlash(filepath.Join("files", res.ID+".jsonl"))
		msgs := make([]proto.Message, 0, len(entries))
		for _, entry := range entries {
			msgs = append(msgs, entry)
			files++
			bytes += entry.Size
		}
		if err := writeFileList(filepath.Join(dest, listRel), msgs); err != nil {
			return err
		}
		sum, _, err := fileSHA(filepath.Join(dest, listRel))
		if err != nil {
			return err
		}
		outPayload := filepath.Join(dest, "resources", res.ID, "payload")
		if err := storage.CopyPayload(payload, outPayload, entries); err != nil {
			return err
		}
		copied++
		if copied == 1 {
			if err := journal.Hit("mid_backup_payload"); err != nil {
				return err
			}
		}
		records = append(records, &backupv1.ResourceRecord{
			Id: res.ID, ProjectId: res.ProjectID, Kind: res.Kind, State: res.State, Generation: res.Generation,
			FileList: listRel, FileListSha256: sum, FileCount: int64(len(entries)),
		})
	}
	after, err := snapshotContainers(ctx, s.Docker)
	if err != nil {
		return err
	}
	if err := containersUnchanged(before, after); err != nil {
		return err
	}
	now := s.stamp()
	if _, err := s.DB.Queries().UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
		State: "VERIFYING", UpdatedAt: now, ID: id, State_2: "CAPTURING",
	}); err != nil {
		return err
	}
	dbSum, _, err := fileSHA(filepath.Join(dest, "aic.db"))
	if err != nil {
		return err
	}
	epoch, err := s.DB.Queries().GetInstallationState(ctx)
	if err != nil {
		return err
	}
	migrations, err := s.DB.AppliedMigrations(ctx)
	if err != nil {
		return err
	}
	man := &backupv1.Manifest{
		FormatVersion: formatVersion, ExportId: id, Name: filepath.Base(dest),
		SchemaMigrations: migrations, AicdVersion: s.Config.Version, AicdCommit: s.Config.Commit,
		SourceInstallationEpoch: epoch.InstallationEpoch, BackendType: "host-directory",
		Ownership: &backupv1.OwnershipMapping{
			RemapEnabled: s.Config.Remap.Enabled, RemapUser: s.Config.RemapUser,
			SubuidStart: s.Config.Remap.SubuidStart, SubuidCount: s.Config.Remap.SubuidCount,
			SubgidStart: s.Config.Remap.SubgidStart, SubgidCount: s.Config.Remap.SubgidCount,
			JobUid: s.Config.JobUID, JobGid: s.Config.JobGID,
			ProjectUidBase: s.Config.UIDBase, ProjectGidBase: s.Config.GIDBase, ProjectIdCount: s.Config.IDCount,
		},
		Resources: records, Omissions: omissions,
		CaptureStartedAt: started, CaptureFinishedAt: s.stamp(),
		FileCount: files, ByteCount: bytes, DbSha256: dbSum,
	}
	if err := writeJSON(filepath.Join(dest, "manifest.json"), man); err != nil {
		return err
	}
	if err := journal.Hit("after_manifest_rename"); err != nil {
		return err
	}
	if _, err := Verify(dest); err != nil {
		return err
	}
	finished := s.stamp()
	if _, err := s.DB.Queries().FinishBackupExport(ctx, sqlcgen.FinishBackupExportParams{
		State: "AVAILABLE", UpdatedAt: finished, FinishedAt: &finished,
		FileCount: files, ByteCount: bytes, ID: id, State_2: "VERIFYING",
	}); err != nil {
		return err
	}
	_, err = s.DB.Queries().OpenMaintenanceBarrier(ctx, finished)
	return err
}

func (s *Service) fail(ctx context.Context, id string, cause error) error {
	now := s.stamp()
	row, err := s.DB.Queries().GetBackupExport(ctx, id)
	if err != nil {
		return err
	}
	if row.State == "CAPTURING" || row.State == "VERIFYING" {
		_, _ = s.DB.Queries().FinishBackupExport(ctx, sqlcgen.FinishBackupExportParams{
			State: "FAILED", UpdatedAt: now, FinishedAt: &now, Failure: cause.Error(), ID: id, State_2: row.State,
		})
	}
	_, _ = s.DB.Queries().OpenMaintenanceBarrier(ctx, now)
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	return cause
}

// Get returns one export.
func (s *Service) Get(ctx context.Context, id string) (sqlcgen.BackupExport, error) {
	row, err := s.DB.Queries().GetBackupExport(ctx, id)
	if err != nil {
		return sqlcgen.BackupExport{}, ErrNotFound
	}
	return row, nil
}

// List returns every export.
func (s *Service) List(ctx context.Context) ([]sqlcgen.BackupExport, error) {
	return s.DB.Queries().ListBackupExports(ctx)
}
