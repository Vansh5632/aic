package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

const quotaBlock = 512

// QuotaLimit is the byte and inode ceiling observed for one project id.
type QuotaLimit struct {
	Bytes  uint64
	Inodes uint64
}

// QuotaControl sets a project id on a directory and reads the quota back.
// The directory argument for a limit read is any path on the filesystem.
type QuotaControl interface {
	SetProject(dir string, projid uint32, limit QuotaLimit) error
	GetProject(dir string, projid uint32) (QuotaLimit, error)
	ClearProject(dir string, projid uint32) error
}

// QuotaAdmission is the storage queue. A nil admission skips the queue.
type QuotaAdmission interface {
	EnqueueStorage(ctx context.Context, projectID, resourceID, operationID, key string, bytes, inodes int64) error
	Schedule(ctx context.Context) error
	StorageAdmitted(ctx context.Context, resourceID string) (bool, error)
}

// projectRoot reports whether a directory inherits an XFS project id.
// QuotaControl stays at three methods. A fake used in unit tests can still
// report inheritance without a real XFS mount.
type projectRoot interface {
	RootInheritsProject(dir string) (projid uint32, inherits bool, err error)
}

// prepareCreateFill stores the project id, admits the quota request, then sets
// the project id and the byte and inode limit on the staging directory before
// import or clone writes files. Admission cannot reserve a storage head whose
// project id is still missing. ADR-0015 uses the same order on restore: the id
// and the limit are set on the empty directory before files are written, so
// later entries inherit them. The quota is read back again after publication.
func (s *Service) prepareCreateFill(ctx context.Context, op sqlcgen.Operation, row sqlcgen.StorageResource, req *apiv1.OperationRequest) (func(string) error, sqlcgen.StorageResource, error) {
	fill := s.fill(ctx, req)
	bytes, inodes := req.GetStorageBytes(), req.GetStorageInodes()
	if bytes == 0 && inodes == 0 {
		return fill, row, nil
	}
	if s.Quotas == nil {
		return nil, row, fmt.Errorf("storage quota control is not configured: %w", ErrRejected)
	}
	if bytes <= 0 || inodes <= 0 || bytes%quotaBlock != 0 {
		return nil, row, fmt.Errorf("storage quota must be a positive multiple of %d bytes: %w", quotaBlock, ErrRejected)
	}
	projid, err := s.ensureProjid(ctx, row)
	if err != nil {
		return nil, row, err
	}
	fresh, err := s.DB.Queries().GetStorageResource(ctx, row.ID)
	if err != nil {
		return nil, row, err
	}
	if err := s.admitStorage(ctx, op, fresh, req); err != nil {
		return nil, fresh, err
	}
	if err := s.refuseInheritedRoot(); err != nil {
		return nil, fresh, err
	}
	inner := fill
	limit := QuotaLimit{Bytes: uint64(bytes), Inodes: uint64(inodes)}
	return func(stage string) error {
		if err := s.Quotas.SetProject(stage, projid, limit); err != nil {
			return err
		}
		if inner == nil {
			return os.Mkdir(filepath.Join(stage, "payload"), 0o755)
		}
		return inner(stage)
	}, fresh, nil
}

func (s *Service) refuseInheritedRoot() error {
	checker, ok := s.Quotas.(projectRoot)
	if !ok {
		return nil
	}
	projid, inherits, err := checker.RootInheritsProject(s.Config.Root)
	if err != nil {
		return err
	}
	if inherits {
		return fmt.Errorf("storage root inherits XFS project id %d: %w", projid, ErrDefinitive)
	}
	return nil
}

func (s *Service) admitStorage(ctx context.Context, op sqlcgen.Operation, row sqlcgen.StorageResource, req *apiv1.OperationRequest) error {
	bytes, inodes := req.GetStorageBytes(), req.GetStorageInodes()
	if bytes == 0 && inodes == 0 {
		return nil
	}
	if bytes <= 0 || inodes <= 0 || bytes%quotaBlock != 0 {
		return fmt.Errorf("storage quota must be a positive multiple of %d bytes: %w", quotaBlock, ErrRejected)
	}
	if s.Quotas == nil {
		return fmt.Errorf("storage quota control is not configured: %w", ErrRejected)
	}
	if s.Admission == nil {
		return nil
	}
	if err := s.Admission.EnqueueStorage(ctx, row.ProjectID, row.ID, op.ID, op.IdempotencyKey, bytes, inodes); err != nil {
		return err
	}
	if err := s.Admission.Schedule(ctx); err != nil {
		return err
	}
	ok, err := s.Admission.StorageAdmitted(ctx, row.ID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("storage request is waiting: %w", ErrRejected)
	}
	return nil
}

// admitStorageUnlessReserved skips a second enqueue when prepareCreateFill
// already reserved this resource. A retry still admits when no reservation is open.
func (s *Service) admitStorageUnlessReserved(ctx context.Context, op sqlcgen.Operation, row sqlcgen.StorageResource, req *apiv1.OperationRequest) error {
	_, err := s.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return s.admitStorage(ctx, op, row, req)
}

func (s *Service) applyQuota(ctx context.Context, op sqlcgen.Operation, row sqlcgen.StorageResource, req *apiv1.OperationRequest) error {
	bytes, inodes := req.GetStorageBytes(), req.GetStorageInodes()
	if bytes == 0 && inodes == 0 {
		return nil
	}
	if bytes <= 0 || inodes <= 0 || bytes%quotaBlock != 0 {
		return fmt.Errorf("storage quota must be a positive multiple of %d bytes: %w", quotaBlock, ErrRejected)
	}
	if s.Quotas == nil {
		return fmt.Errorf("storage quota control is not configured: %w", ErrRejected)
	}
	projid, err := s.ensureProjid(ctx, row)
	if err != nil {
		return err
	}
	if err := s.admitStorageUnlessReserved(ctx, op, row, req); err != nil {
		return err
	}
	dir := filepath.Join(s.Config.Root, "resources", row.ID)
	limit := QuotaLimit{Bytes: uint64(bytes), Inodes: uint64(inodes)}
	if err := s.Quotas.SetProject(dir, projid, limit); err != nil {
		return err
	}
	got, err := s.Quotas.GetProject(s.Config.Root, projid)
	if err != nil {
		return err
	}
	if got != limit {
		if err := s.putReservation(ctx, row, op.ID, int64(projid), bytes, inodes, string(lifecycle.AllocReconciling)); err != nil {
			return err
		}
		return fmt.Errorf("storage quota readback mismatch: %w", ErrRejected)
	}
	if err := journal.Hit("after_quota_set_before_ready"); err != nil {
		return err
	}
	return s.putReservation(ctx, row, op.ID, int64(projid), bytes, inodes, string(lifecycle.AllocActive))
}

func (s *Service) ensureProjid(ctx context.Context, row sqlcgen.StorageResource) (uint32, error) {
	if row.XfsProjid != nil {
		if *row.XfsProjid <= 0 || *row.XfsProjid > math.MaxUint32 {
			return 0, fmt.Errorf("stored project id: %w", ErrRejected)
		}
		return uint32(*row.XfsProjid), nil
	}
	next, err := s.DB.Queries().NextXFSProjid(ctx)
	if err != nil {
		return 0, err
	}
	if next <= 0 || next > math.MaxUint32 {
		return 0, fmt.Errorf("project id counter: %w", ErrRejected)
	}
	rows, err := s.DB.Queries().SetStorageProjid(ctx, sqlcgen.SetStorageProjidParams{XfsProjid: &next, ID: row.ID})
	if err != nil {
		return 0, err
	}
	if rows != 1 {
		return 0, journal.ErrStale
	}
	return uint32(next), nil
}

func (s *Service) putReservation(ctx context.Context, row sqlcgen.StorageResource, opID string, projid, bytes, inodes int64, state string) error {
	open, err := s.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if errors.Is(err, sql.ErrNoRows) {
		gen, err := s.policyGeneration(ctx)
		if err != nil {
			return err
		}
		return s.DB.Queries().InsertStorageReservation(ctx, sqlcgen.InsertStorageReservationParams{
			ID: s.NewID(), ResourceID: row.ID, ProjectID: row.ProjectID, XfsProjid: projid,
			ByteQuota: bytes, InodeQuota: inodes, State: state, OperationID: opID,
			PolicyGeneration: gen, CreatedAt: s.stamp(),
		})
	}
	if err != nil {
		return err
	}
	if open.State == state {
		return nil
	}
	rows, err := s.DB.Queries().UpdateStorageReservationState(ctx, sqlcgen.UpdateStorageReservationStateParams{
		State: state, ID: open.ID, State_2: open.State,
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		return journal.ErrStale
	}
	return nil
}

func (s *Service) policyGeneration(ctx context.Context) (int64, error) {
	row, err := s.DB.Queries().GetHostPolicy(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return row.Generation, nil
}

// releaseFailedCreateQuota clears a quota set for a create that will not
// become READY, then releases the reservation. A missing reservation still
// clears the kernel limit, because the limit is applied before publication.
// Files that are still on disk keep the charge (FR-98).
func (s *Service) releaseFailedCreateQuota(ctx context.Context, row sqlcgen.StorageResource) error {
	for _, parent := range []string{"staging", "resources"} {
		_, err := os.Lstat(filepath.Join(s.Config.Root, parent, row.ID))
		if err == nil {
			return fmt.Errorf("failed create left files in %s: %w", parent, ErrRejected)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err := s.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err == nil {
		return s.releaseQuota(ctx, row)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if row.XfsProjid == nil || *row.XfsProjid <= 0 || s.Quotas == nil {
		return nil
	}
	if *row.XfsProjid > math.MaxUint32 {
		return fmt.Errorf("stored project id: %w", ErrRejected)
	}
	projid := uint32(*row.XfsProjid)
	if err := s.Quotas.ClearProject(s.Config.Root, projid); err != nil {
		return err
	}
	got, err := s.Quotas.GetProject(s.Config.Root, projid)
	if err != nil {
		return err
	}
	if got.Bytes != 0 || got.Inodes != 0 {
		return fmt.Errorf("quota still charged: %w", ErrRejected)
	}
	return nil
}

func (s *Service) createQuotaHeld(ctx context.Context, row sqlcgen.StorageResource) (bool, error) {
	_, err := s.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if row.XfsProjid == nil || *row.XfsProjid <= 0 || *row.XfsProjid > math.MaxUint32 || s.Quotas == nil {
		return false, nil
	}
	got, err := s.Quotas.GetProject(s.Config.Root, uint32(*row.XfsProjid))
	if err != nil {
		return false, err
	}
	return got.Bytes != 0 || got.Inodes != 0, nil
}

func (s *Service) releaseQuota(ctx context.Context, row sqlcgen.StorageResource) error {
	open, err := s.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.Quotas == nil {
		return fmt.Errorf("storage quota control is not configured: %w", ErrRejected)
	}
	if open.XfsProjid <= 0 || open.XfsProjid > math.MaxUint32 {
		return fmt.Errorf("stored project id: %w", ErrRejected)
	}
	projid := uint32(open.XfsProjid)
	if err := s.Quotas.ClearProject(s.Config.Root, projid); err != nil {
		return s.blockReservation(ctx, open, err)
	}
	got, err := s.Quotas.GetProject(s.Config.Root, projid)
	if err != nil {
		return s.blockReservation(ctx, open, err)
	}
	if got.Bytes != 0 || got.Inodes != 0 {
		return s.blockReservation(ctx, open, fmt.Errorf("quota still charged: %w", ErrRejected))
	}
	if open.State == string(lifecycle.AllocReleased) {
		return nil
	}
	rows, err := s.DB.Queries().UpdateStorageReservationState(ctx, sqlcgen.UpdateStorageReservationStateParams{
		State: string(lifecycle.AllocReleased), ID: open.ID, State_2: open.State,
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		return journal.ErrStale
	}
	return nil
}

func (s *Service) blockReservation(ctx context.Context, open sqlcgen.StorageQuotaReservation, cause error) error {
	if open.State != string(lifecycle.AllocBlocked) {
		_, _ = s.DB.Queries().UpdateStorageReservationState(ctx, sqlcgen.UpdateStorageReservationStateParams{
			State: string(lifecycle.AllocBlocked), ID: open.ID, State_2: open.State,
		})
	}
	return cause
}

// ReconcileQuotas compares each charged reservation with the filesystem report.
func (s *Service) ReconcileQuotas(ctx context.Context) error {
	if s.Quotas == nil {
		return nil
	}
	rows, err := s.DB.Queries().ListChargedStorageReservations(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.State != string(lifecycle.AllocActive) || row.XfsProjid <= 0 || row.XfsProjid > math.MaxUint32 {
			continue
		}
		got, err := s.Quotas.GetProject(s.Config.Root, uint32(row.XfsProjid))
		if err != nil {
			return err
		}
		if got.Bytes == uint64(row.ByteQuota) && got.Inodes == uint64(row.InodeQuota) {
			continue
		}
		if _, err := s.DB.Queries().UpdateStorageReservationState(ctx, sqlcgen.UpdateStorageReservationStateParams{
			State: string(lifecycle.AllocReconciling), ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
	}
	return nil
}
