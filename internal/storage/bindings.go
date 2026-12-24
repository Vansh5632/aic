package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/mattn/go-sqlite3"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

// Bind reserves one environment's access to a ready resource.
func (s *Service) Bind(ctx context.Context, key, projectID, environmentID, resourceID, target, mode string, generation int64) (sqlcgen.StorageBinding, error) {
	if key == "" || projectID == "" || environmentID == "" || resourceID == "" {
		return sqlcgen.StorageBinding{}, fmt.Errorf("binding fields are required: %w", ErrRejected)
	}
	if mode != ModeReadOnly && mode != ModeExclusive {
		return sqlcgen.StorageBinding{}, fmt.Errorf("access mode %s: %w", mode, ErrRejected)
	}
	if err := ValidTarget(target); err != nil {
		return sqlcgen.StorageBinding{}, fmt.Errorf("%w: %s", ErrRejected, err)
	}
	req := &apiv1.OperationRequest{
		OperationType: opBind, ProjectId: projectID, EnvironmentId: environmentID, TargetId: resourceID,
		MountTarget: target, AccessMode: mode, ExpectedGeneration: generation,
	}
	fp, err := journal.Fingerprint(req)
	if err != nil {
		return sqlcgen.StorageBinding{}, err
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		return sqlcgen.StorageBinding{}, err
	}
	var bindingID string
	err = s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		existing, err := q.GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: "RESOURCE", ScopeID: resourceID, IdempotencyKey: key,
		})
		if err == nil {
			if !bytes.Equal(existing.Fingerprint, fp) {
				return journal.ErrConflict
			}
			bindingID = existing.TargetID
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		resource, err := q.GetStorageResource(ctx, resourceID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if resource.ProjectID != projectID || resource.State != string(ResReady) || resource.Generation != generation {
			return fmt.Errorf("resource is not ready at generation %d: %w", generation, ErrRejected)
		}
		env, err := q.GetEnvironment(ctx, environmentID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if env.ProjectID != projectID {
			return fmt.Errorf("environment project: %w", ErrRejected)
		}
		current, err := q.ListStorageBindingsByEnvironment(ctx, sqlcgen.ListStorageBindingsByEnvironmentParams{
			EnvironmentID: environmentID, ProjectID: projectID,
		})
		if err != nil {
			return err
		}
		for _, binding := range current {
			if binding.State == string(BindRemoved) {
				continue
			}
			if TargetsOverlap(binding.MountTarget, target) {
				return fmt.Errorf("mount target overlaps %s: %w", binding.MountTarget, ErrRejected)
			}
		}
		live, err := q.ListStorageBindingsByResource(ctx, resourceID)
		if err != nil {
			return err
		}
		for _, binding := range live {
			if binding.State != string(BindActive) && binding.State != string(BindRevoking) {
				continue
			}
			if binding.AccessMode != mode {
				return fmt.Errorf("mixed bindings: %w", ErrRejected)
			}
		}
		if mode == ModeExclusive {
			writers, err := q.CountLiveWriters(ctx, sqlcgen.CountLiveWritersParams{ResourceID: resourceID, RuntimeInstanceID: ""})
			if err != nil {
				return err
			}
			if writers > 0 {
				return journal.ErrFenced
			}
		}
		bindingID = s.NewID()
		if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: s.NewID(), ScopeType: "RESOURCE", ScopeID: resourceID, IdempotencyKey: key,
			Fingerprint: fp, Payload: payload, State: "SUCCEEDED", OperationType: opBind,
			TargetID: bindingID, Revision: 1, CreatedAt: s.stamp(),
		}); err != nil {
			return err
		}
		return q.InsertStorageBinding(ctx, sqlcgen.InsertStorageBindingParams{
			ID: bindingID, ProjectID: projectID, EnvironmentID: environmentID, ResourceID: resourceID,
			MountTarget: target, AccessMode: mode, State: string(BindActive), Generation: 1, CreatedAt: s.stamp(),
		})
	})
	if err != nil {
		if mixed(err) {
			return sqlcgen.StorageBinding{}, fmt.Errorf("%w: %s", ErrRejected, err)
		}
		return sqlcgen.StorageBinding{}, err
	}
	return s.DB.Queries().GetStorageBinding(ctx, bindingID)
}

// Unbind moves a binding to REVOKING and keeps the reservation.
func (s *Service) Unbind(ctx context.Context, key, projectID, bindingID string, generation int64) (sqlcgen.StorageBinding, error) {
	if key == "" || projectID == "" || bindingID == "" {
		return sqlcgen.StorageBinding{}, fmt.Errorf("unbind fields are required: %w", ErrRejected)
	}
	current, err := s.DB.Queries().GetStorageBinding(ctx, bindingID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlcgen.StorageBinding{}, ErrNotFound
		}
		return sqlcgen.StorageBinding{}, err
	}
	req := &apiv1.OperationRequest{
		OperationType: opUnbind, ProjectId: projectID, BindingId: bindingID, TargetId: current.ResourceID,
		ExpectedGeneration: generation,
	}
	fp, err := journal.Fingerprint(req)
	if err != nil {
		return sqlcgen.StorageBinding{}, err
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		return sqlcgen.StorageBinding{}, err
	}
	err = s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		existing, err := q.GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: "RESOURCE", ScopeID: current.ResourceID, IdempotencyKey: key,
		})
		if err == nil {
			if !bytes.Equal(existing.Fingerprint, fp) {
				return journal.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		binding, err := q.GetStorageBinding(ctx, bindingID)
		if err != nil {
			return err
		}
		if binding.ProjectID != projectID {
			return fmt.Errorf("binding project: %w", ErrRejected)
		}
		if binding.State == string(BindRemoved) || binding.State == string(BindRevoking) {
			return nil
		}
		if binding.Generation != generation {
			return journal.ErrStale
		}
		rows, err := q.UpdateStorageBindingState(ctx, sqlcgen.UpdateStorageBindingStateParams{
			State: string(BindRevoking), ID: bindingID, State_2: string(BindActive), Generation: generation,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: s.NewID(), ScopeType: "RESOURCE", ScopeID: binding.ResourceID, IdempotencyKey: key,
			Fingerprint: fp, Payload: payload, State: "SUCCEEDED", OperationType: opUnbind,
			TargetID: bindingID, Revision: 1, CreatedAt: s.stamp(),
		})
	})
	if err != nil {
		return sqlcgen.StorageBinding{}, err
	}
	return s.DB.Queries().GetStorageBinding(ctx, bindingID)
}

func mixed(err error) bool {
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && strings.Contains(sqliteErr.Error(), "mixed read-only") {
		return true
	}
	return strings.Contains(err.Error(), "UNIQUE constraint")
}
