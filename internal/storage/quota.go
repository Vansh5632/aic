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

// prepareCreateFill stores the project id, admits the quota request, then sets
// project inheritance on the staging directory before import or clone writes
// files. Admission cannot reserve a storage head whose project id is still
// missing. ADR-0015 uses the same inheritance order on restore: entries created
// afterwards inherit the id, including symlink inodes. The quota limit itself
// is still applied only after publish.
func (s *Service) prepareCreateFill(ctx context.Context, op sqlcgen.Operation, row sqlcgen.StorageResource, req *apiv1.OperationRequest) (func(string) error, sqlcgen.StorageResource, error) {
	fill := s.fill(ctx, req)
	bytes, inodes := req.GetStorageBytes(), req.GetStorageInodes()
	if bytes == 0 && inodes == 0 {
		return fill, row, nil
	}
	if _, ok := s.Quotas.(XFSQuota); !ok {
		return fill, row, nil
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
	inner := fill
	return func(stage string) error {
		if err := setProjectID(stage, projid); err != nil {
			return err
		}
		if inner == nil {
			return os.Mkdir(filepath.Join(stage, "payload"), 0o755)
		}
		return inner(stage)
	}, fresh, nil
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
