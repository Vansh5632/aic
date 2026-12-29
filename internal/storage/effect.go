package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

type createEffect struct{ s *Service }

func (e createEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	unlock := e.s.hold(op.TargetID)
	defer unlock()
	row, err := e.s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if err != nil {
		return err
	}
	if row.State == string(ResReady) {
		return nil
	}
	if row.State == string(ResProvisionFailed) {
		if err := e.s.releaseFailedCreateQuota(ctx, row); err != nil {
			return err
		}
		return fmt.Errorf("provision failed: %w", ErrDefinitive)
	}
	if row.State != string(ResProvisioning) {
		return fmt.Errorf("resource state %s: %w", row.State, ErrRejected)
	}
	var req apiv1.OperationRequest
	if err := proto.Unmarshal(op.Payload, &req); err != nil {
		return err
	}
	host := Host{Root: e.s.Config.Root, UID: int(row.OwnerUid), GID: int(row.OwnerGid)}
	fill, row, err := e.s.prepareCreateFill(ctx, op, row, &req)
	if err != nil {
		return e.failCreate(ctx, row, err)
	}
	ident, err := host.Publish(row.ID, fill)
	if err != nil {
		return e.failCreate(ctx, row, err)
	}
	if err := e.s.applyQuota(ctx, op, row, &req); err != nil {
		return err
	}
	dev, ino := ident.MarkerDev, ident.MarkerIno
	pdev, pino := ident.PayloadDev, ident.PayloadIno
	rows, err := e.s.DB.Queries().MarkStorageResourceReady(ctx, sqlcgen.MarkStorageResourceReadyParams{
		IdentityDev: &dev, IdentityIno: &ino, PayloadDev: &pdev, PayloadIno: &pino,
		ID: row.ID, Generation: row.Generation,
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		return journal.ErrStale
	}
	return nil
}

func (e createEffect) failCreate(ctx context.Context, row sqlcgen.StorageResource, cause error) error {
	if errors.Is(cause, ErrDefinitive) && !errors.Is(cause, journal.ErrCrashed) {
		if err := e.s.releaseFailedCreateQuota(ctx, row); err != nil {
			return err
		}
		_, _ = e.s.DB.Queries().UpdateStorageResourceState(ctx, sqlcgen.UpdateStorageResourceStateParams{
			State: string(ResProvisionFailed), ID: row.ID, State_2: string(ResProvisioning), Generation: row.Generation,
		})
	}
	return cause
}

func (e deleteEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	return e.s.purge(ctx, op)
}

type deleteEffect struct{ s *Service }

func (s *Service) purge(ctx context.Context, op sqlcgen.Operation) error {
	unlock := s.hold(op.TargetID)
	defer unlock()
	row, err := s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if err != nil {
		return err
	}
	if row.State == string(ResPurged) {
		return nil
	}
	host := s.host()
	opID := op.ID
	if row.DeletionOperationID != nil && *row.DeletionOperationID != "" {
		opID = *row.DeletionOperationID
	}
	switch ResourceState(row.State) {
	case ResDeleteRequested:
		present, err := host.QuarantineExists(opID)
		if err != nil {
			return err
		}
		if !present {
			if row.IdentityDev == nil || row.IdentityIno == nil {
				return ErrIdentity
			}
			if err := host.Quarantine(row.ID, opID, *row.IdentityDev, *row.IdentityIno); err != nil {
				return err
			}
		}
		if _, err := s.DB.Queries().UpdateStorageResourceState(ctx, sqlcgen.UpdateStorageResourceStateParams{
			State: string(ResQuarantined), ID: row.ID, State_2: string(ResDeleteRequested), Generation: row.Generation,
		}); err != nil {
			return err
		}
		row, err = s.DB.Queries().GetStorageResource(ctx, row.ID)
		if err != nil {
			return err
		}
		fallthrough
	case ResQuarantined:
		if err := host.Purge(opID); err != nil {
			return err
		}
		if err := s.releaseQuota(ctx, row); err != nil {
			return err
		}
		stamp := s.stamp()
		rows, err := s.DB.Queries().MarkStorageResourcePurged(ctx, sqlcgen.MarkStorageResourcePurgedParams{
			PurgedAt: &stamp, ID: row.ID, Generation: row.Generation,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return nil
	default:
		return fmt.Errorf("resource state %s: %w", row.State, ErrRejected)
	}
}

type ownerEffect struct{ s *Service }

func (e ownerEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	unlock := e.s.hold(op.TargetID)
	defer unlock()
	row, err := e.s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if err != nil {
		return err
	}
	uid, gid, err := e.s.fileOwner(ctx, row.ProjectID)
	if err != nil {
		return err
	}
	if err := e.s.host().Chown(row.ID, int(uid), int(gid)); err != nil {
		return err
	}
	rows, err := e.s.DB.Queries().SetStorageResourceOwner(ctx, sqlcgen.SetStorageResourceOwnerParams{
		OwnerUid: uid, OwnerGid: gid, ID: row.ID, Generation: row.Generation,
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		fresh, getErr := e.s.DB.Queries().GetStorageResource(ctx, row.ID)
		if getErr == nil && fresh.OwnerUid == uid && fresh.OwnerGid == gid {
			return nil
		}
		return journal.ErrStale
	}
	return nil
}

// Inspect classifies a storage operation. Other operation types are left untouched.
func (s *Service) Inspect(ctx context.Context, op sqlcgen.Operation) (journal.Inspection, error) {
	switch op.OperationType {
	case opCreate:
		return s.inspectCreate(ctx, op)
	case opDelete:
		return s.inspectDelete(ctx, op)
	case opOwner:
		return s.inspectOwner(ctx, op)
	default:
		return journal.Inspection{Unavailable: true}, nil
	}
}

func (s *Service) inspectCreate(ctx context.Context, op sqlcgen.Operation) (journal.Inspection, error) {
	row, err := s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if errors.Is(err, sql.ErrNoRows) {
		return journal.Inspection{SafeToRepeat: true}, nil
	}
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	if row.State == string(ResProvisioning) && s.running(row.ID) {
		return journal.Inspection{Unavailable: true}, nil
	}
	switch ResourceState(row.State) {
	case ResReady:
		if _, _, err := s.host().InspectPublished(row.ID); errors.Is(err, ErrIdentity) {
			_, _ = s.DB.Queries().UpdateStorageResourceState(ctx, sqlcgen.UpdateStorageResourceStateParams{
				State: string(ResRecovery), ID: row.ID, State_2: row.State, Generation: row.Generation,
			})
			return journal.Inspection{Unavailable: true}, nil
		} else if err != nil {
			return journal.Inspection{Unavailable: true}, nil
		}
		return journal.Inspection{EffectDone: true}, nil
	case ResProvisionFailed:
		held, err := s.createQuotaHeld(ctx, row)
		if err != nil {
			return journal.Inspection{Unavailable: true}, nil
		}
		if held {
			return journal.Inspection{SafeToRepeat: true}, nil
		}
		return journal.Inspection{DefinitiveFailure: true}, nil
	case ResRecovery:
		return journal.Inspection{Unavailable: true}, nil
	}
	ident, ok, err := s.host().InspectPublished(row.ID)
	if errors.Is(err, ErrIdentity) {
		_, _ = s.DB.Queries().UpdateStorageResourceState(ctx, sqlcgen.UpdateStorageResourceStateParams{
			State: string(ResRecovery), ID: row.ID, State_2: row.State, Generation: row.Generation,
		})
		return journal.Inspection{Unavailable: true}, nil
	}
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	if ok {
		var req apiv1.OperationRequest
		if err := proto.Unmarshal(op.Payload, &req); err != nil {
			return journal.Inspection{Unavailable: true}, nil
		}
		if req.GetStorageBytes() > 0 || req.GetStorageInodes() > 0 {
			open, err := s.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
			if errors.Is(err, sql.ErrNoRows) {
				if _, ok := s.Quotas.(XFSQuota); ok {
					dir := filepath.Join(s.Config.Root, "resources", row.ID)
					if row.XfsProjid == nil || *row.XfsProjid <= 0 {
						found, err := treeHasSymlink(dir)
						if err != nil || found {
							return journal.Inspection{Unavailable: true}, nil
						}
					} else if err := proveProjectSymlinks(dir, uint32(*row.XfsProjid)); err != nil {
						// The published tree cannot take this quota. Leave
						// the operation unresolved and continue other work.
						return journal.Inspection{Unavailable: true}, nil
					}
				}
				return journal.Inspection{SafeToRepeat: true}, nil
			}
			if err != nil {
				return journal.Inspection{Unavailable: true}, nil
			}
			switch open.State {
			case string(lifecycle.AllocActive):
			case string(lifecycle.AllocReconciling), string(lifecycle.AllocBlocked):
				return journal.Inspection{Unavailable: true}, nil
			default:
				return journal.Inspection{SafeToRepeat: true}, nil
			}
		}
		dev, ino := ident.MarkerDev, ident.MarkerIno
		pdev, pino := ident.PayloadDev, ident.PayloadIno
		if row.State == string(ResProvisioning) {
			_, _ = s.DB.Queries().MarkStorageResourceReady(ctx, sqlcgen.MarkStorageResourceReadyParams{
				IdentityDev: &dev, IdentityIno: &ino, PayloadDev: &pdev, PayloadIno: &pino,
				ID: row.ID, Generation: row.Generation,
			})
		}
		return journal.Inspection{EffectDone: true}, nil
	}
	if row.State == string(ResProvisioning) {
		return journal.Inspection{SafeToRepeat: true}, nil
	}
	return journal.Inspection{Unavailable: true}, nil
}

func (s *Service) inspectDelete(ctx context.Context, op sqlcgen.Operation) (journal.Inspection, error) {
	row, err := s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	if row.State == string(ResPurged) {
		return journal.Inspection{EffectDone: true}, nil
	}
	if row.State == string(ResRecovery) {
		return journal.Inspection{Unavailable: true}, nil
	}
	_, published, err := s.host().InspectPublished(row.ID)
	if errors.Is(err, ErrIdentity) {
		_, _ = s.DB.Queries().UpdateStorageResourceState(ctx, sqlcgen.UpdateStorageResourceStateParams{
			State: string(ResRecovery), ID: row.ID, State_2: row.State, Generation: row.Generation,
		})
		return journal.Inspection{Unavailable: true}, nil
	}
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	opID := op.ID
	if row.DeletionOperationID != nil {
		opID = *row.DeletionOperationID
	}
	quarantined, err := s.host().QuarantineExists(opID)
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	if !published && !quarantined && row.State == string(ResDeleteRequested) {
		_, _ = s.DB.Queries().UpdateStorageResourceState(ctx, sqlcgen.UpdateStorageResourceStateParams{
			State: string(ResRecovery), ID: row.ID, State_2: row.State, Generation: row.Generation,
		})
		return journal.Inspection{Unavailable: true}, nil
	}
	if row.State == string(ResDeleteRequested) || row.State == string(ResQuarantined) {
		return journal.Inspection{SafeToRepeat: true}, nil
	}
	return journal.Inspection{Unavailable: true}, nil
}

func (s *Service) inspectOwner(ctx context.Context, op sqlcgen.Operation) (journal.Inspection, error) {
	row, err := s.DB.Queries().GetStorageResource(ctx, op.TargetID)
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	uid, gid, err := s.fileOwner(ctx, row.ProjectID)
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	if row.OwnerUid == uid && row.OwnerGid == gid {
		return journal.Inspection{EffectDone: true}, nil
	}
	return journal.Inspection{SafeToRepeat: true}, nil
}

// Reconcile resumes storage operations left EXECUTING or UNCERTAIN.
func (s *Service) Reconcile(ctx context.Context) error {
	if err := s.ReconcileQuotas(ctx); err != nil {
		return err
	}
	now := func() (string, string) { return s.NewID(), s.stamp() }
	for _, state := range []string{string(lifecycle.OpExecuting), string(lifecycle.OpUncertain)} {
		err := journal.Reconcile(ctx, s.tx(), func(ctx context.Context) ([]sqlcgen.Operation, error) {
			ops, err := s.DB.Queries().ListOperationsByState(ctx, state)
			if err != nil {
				return nil, err
			}
			var mine []sqlcgen.Operation
			for _, op := range ops {
				switch op.OperationType {
				case opCreate, opDelete, opOwner:
					mine = append(mine, op)
				}
			}
			return mine, nil
		}, s, storageEffect{s}, now)
		if err != nil {
			return err
		}
	}
	return nil
}

type storageEffect struct{ s *Service }

func (e storageEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	switch op.OperationType {
	case opCreate:
		return createEffect{e.s}.Do(ctx, op)
	case opDelete:
		return deleteEffect{e.s}.Do(ctx, op)
	case opOwner:
		return ownerEffect{e.s}.Do(ctx, op)
	default:
		return fmt.Errorf("operation %s", op.OperationType)
	}
}
