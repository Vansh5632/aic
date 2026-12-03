package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"golang.org/x/sys/unix"
)

// Plan builds the mount plan for one runtime from ACTIVE bindings.
// An exclusive writer is refused while an earlier generation is still attached.
func (s *Service) Plan(ctx context.Context, environmentID, runtimeID string) (journal.MountPlan, error) {
	rows, err := s.DB.Queries().ListActiveBindingsByEnvironment(ctx, environmentID)
	if err != nil {
		return journal.MountPlan{}, err
	}
	entries := make([]journal.PlannedMount, 0, len(rows))
	for _, binding := range rows {
		if binding.AccessMode == ModeExclusive {
			writers, err := s.DB.Queries().CountLiveWriters(ctx, sqlcgen.CountLiveWritersParams{
				ResourceID: binding.ResourceID, RuntimeInstanceID: runtimeID,
			})
			if err != nil {
				return journal.MountPlan{}, err
			}
			if writers > 0 {
				return journal.MountPlan{}, journal.ErrFenced
			}
		}
		resource, err := s.DB.Queries().GetStorageResource(ctx, binding.ResourceID)
		if err != nil {
			return journal.MountPlan{}, err
		}
		if resource.State != string(ResReady) || resource.PayloadDev == nil || resource.PayloadIno == nil {
			return journal.MountPlan{}, fmt.Errorf("resource %s is not ready: %w", resource.ID, ErrRejected)
		}
		entries = append(entries, journal.PlannedMount{
			Source: payloadPath(s.Config.Root, resource.ID), Destination: binding.MountTarget,
			BindingID: binding.ID, ResourceID: resource.ID, ReadOnly: binding.AccessMode == ModeReadOnly,
			PayloadDev: *resource.PayloadDev, PayloadIno: *resource.PayloadIno,
		})
	}
	plan := Plan{Entries: make([]PlanEntry, len(entries))}
	for i, entry := range entries {
		plan.Entries[i] = PlanEntry{
			BindingID: entry.BindingID, ResourceID: entry.ResourceID, Source: entry.Source,
			Destination: entry.Destination, ReadOnly: entry.ReadOnly,
			PayloadDev: entry.PayloadDev, PayloadIno: entry.PayloadIno,
		}
	}
	sum := planHash(plan.Entries)
	return journal.MountPlan{Hash: sum, Mounts: entries}, nil
}

// CommitPlan stores the plan once. A second commit must carry the same hash.
func (s *Service) CommitPlan(ctx context.Context, runtimeID string, generation int64, plan journal.MountPlan) error {
	existing, err := s.DB.Queries().GetMountPlan(ctx, runtimeID)
	if err == nil {
		if !bytes.Equal(existing.PlanHash, plan.Hash) || existing.Generation != generation {
			return journal.ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := q.InsertMountPlan(ctx, sqlcgen.InsertMountPlanParams{
			RuntimeInstanceID: runtimeID, Generation: generation, PlanHash: plan.Hash, CreatedAt: s.stamp(),
		}); err != nil {
			return err
		}
		for _, mount := range plan.Mounts {
			readOnly := int64(0)
			if mount.ReadOnly {
				readOnly = 1
			}
			if err := q.InsertMountPlanEntry(ctx, sqlcgen.InsertMountPlanEntryParams{
				RuntimeInstanceID: runtimeID, BindingID: mount.BindingID, ResourceID: mount.ResourceID,
				Source: mount.Source, Destination: mount.Destination, ReadOnly: readOnly,
				PayloadDev: mount.PayloadDev, PayloadIno: mount.PayloadIno,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecordMounts compares an inspection with the committed plan and records each instance.
// The bool is false when the inspection does not match. The plan row is left in place.
func (s *Service) RecordMounts(ctx context.Context, runtimeID string, generation int64, seen journal.MountInspection) (bool, error) {
	plan, err := s.DB.Queries().GetMountPlan(ctx, runtimeID)
	if err != nil {
		return false, err
	}
	if plan.Generation != generation || seen.Generation != fmt.Sprint(generation) {
		return false, nil
	}
	entries, err := s.DB.Queries().ListMountPlanEntries(ctx, runtimeID)
	if err != nil {
		return false, err
	}
	if !mountsMatch(entries, seen.Mounts) {
		return false, nil
	}
	for _, entry := range entries {
		access := AccessVerifiedRW
		if entry.ReadOnly == 1 {
			access = AccessVerifiedRO
		}
		current, err := s.instanceAccess(ctx, runtimeID, entry.BindingID)
		if err != nil {
			return false, err
		}
		if current == access {
			continue
		}
		if current != "" && !ApplyAccess(current, access) {
			return false, nil
		}
		if err := s.DB.Queries().UpsertMountInstance(ctx, sqlcgen.UpsertMountInstanceParams{
			RuntimeInstanceID: runtimeID, BindingID: entry.BindingID, Generation: generation,
			Access: access, ObservedAt: s.stamp(),
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// MarkUnknown records UNKNOWN for plan entries that have no observation yet.
func (s *Service) MarkUnknown(ctx context.Context, runtimeID string) error {
	plan, err := s.DB.Queries().GetMountPlan(ctx, runtimeID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := s.DB.Queries().ListMountPlanEntries(ctx, runtimeID)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		current, err := s.instanceAccess(ctx, runtimeID, entry.BindingID)
		if err != nil {
			return err
		}
		if current != "" {
			continue
		}
		if err := s.DB.Queries().UpsertMountInstance(ctx, sqlcgen.UpsertMountInstanceParams{
			RuntimeInstanceID: runtimeID, BindingID: entry.BindingID, Generation: plan.Generation,
			Access: AccessUnknown, ObservedAt: s.stamp(),
		}); err != nil {
			return err
		}
	}
	return nil
}

// MountsVerified reports whether every committed entry has verified access.
// An environment with no plan is not verified. An empty plan is verified.
func (s *Service) MountsVerified(ctx context.Context, runtimeID string) (bool, error) {
	if _, err := s.DB.Queries().GetMountPlan(ctx, runtimeID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	entries, err := s.DB.Queries().ListMountPlanEntries(ctx, runtimeID)
	if err != nil {
		return false, err
	}
	seen, err := s.DB.Queries().ListMountInstancesByRuntime(ctx, runtimeID)
	if err != nil {
		return false, err
	}
	byBinding := map[string]string{}
	for _, row := range seen {
		byBinding[row.BindingID] = row.Access
	}
	for _, entry := range entries {
		access := byBinding[entry.BindingID]
		want := AccessVerifiedRW
		if entry.ReadOnly == 1 {
			want = AccessVerifiedRO
		}
		if access != want {
			return false, nil
		}
	}
	return true, nil
}

// NoteDetached records DETACHED_VERIFIED for one runtime generation.
func (s *Service) NoteDetached(ctx context.Context, runtimeID string) error {
	return s.DB.Queries().DetachMountInstances(ctx, sqlcgen.DetachMountInstancesParams{
		ObservedAt: s.stamp(), RuntimeInstanceID: runtimeID,
	})
}

// ReleaseEnvironment moves REVOKING bindings to REMOVED after every observation is detached.
func (s *Service) ReleaseEnvironment(ctx context.Context, environmentID string) error {
	env, err := s.DB.Queries().GetEnvironment(ctx, environmentID)
	if err != nil {
		return err
	}
	rows, err := s.DB.Queries().ListStorageBindingsByEnvironment(ctx, sqlcgen.ListStorageBindingsByEnvironmentParams{
		EnvironmentID: environmentID, ProjectID: env.ProjectID,
	})
	if err != nil {
		return err
	}
	for _, binding := range rows {
		if binding.State != string(BindRevoking) && binding.State != string(BindActive) {
			continue
		}
		open, err := s.DB.Queries().CountUndetachedByBinding(ctx, binding.ID)
		if err != nil {
			return err
		}
		if open > 0 {
			return journal.ErrFenced
		}
		if binding.State == string(BindActive) {
			if _, err := s.DB.Queries().UpdateStorageBindingState(ctx, sqlcgen.UpdateStorageBindingStateParams{
				State: string(BindRevoking), ID: binding.ID, State_2: string(BindActive), Generation: binding.Generation,
			}); err != nil {
				return err
			}
			binding.Generation++
			binding.State = string(BindRevoking)
		}
		if _, err := s.DB.Queries().UpdateStorageBindingState(ctx, sqlcgen.UpdateStorageBindingStateParams{
			State: string(BindRemoved), ID: binding.ID, State_2: string(BindRevoking), Generation: binding.Generation,
		}); err != nil {
			return err
		}
	}
	return nil
}

// FinishRevokes releases bindings whose runtime observations are all detached.
func (s *Service) FinishRevokes(ctx context.Context) error {
	rows, err := s.DB.Queries().ListRevokingBindings(ctx)
	if err != nil {
		return err
	}
	for _, binding := range rows {
		open, err := s.DB.Queries().CountUndetachedByBinding(ctx, binding.ID)
		if err != nil {
			return err
		}
		if open > 0 {
			continue
		}
		if _, err := s.DB.Queries().UpdateStorageBindingState(ctx, sqlcgen.UpdateStorageBindingStateParams{
			State: string(BindRemoved), ID: binding.ID, State_2: string(BindRevoking), Generation: binding.Generation,
		}); err != nil {
			return err
		}
	}
	return nil
}

// JobIdentity returns the container user and group allocated for a project.
func (s *Service) JobIdentity(ctx context.Context, projectID string) (uint32, uint32, bool, error) {
	if !s.Config.Remap.Enabled {
		return 0, 0, false, nil
	}
	row, err := s.DB.Queries().GetProjectIdentity(ctx, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, 0, false, nil
		}
		return 0, 0, false, err
	}
	if row.ProjectUid == nil || row.ProjectGid == nil || *row.ProjectUid < 0 || *row.ProjectGid < 0 {
		return 0, 0, false, nil
	}
	return uint32(*row.ProjectUid), uint32(*row.ProjectGid), true, nil
}

func (s *Service) instanceAccess(ctx context.Context, runtimeID, bindingID string) (string, error) {
	rows, err := s.DB.Queries().ListMountInstancesByRuntime(ctx, runtimeID)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.BindingID == bindingID {
			return row.Access, nil
		}
	}
	return "", nil
}

func mountsMatch(entries []sqlcgen.MountPlanEntry, seen []journal.MountView) bool {
	extra := map[string]journal.MountView{}
	for _, mount := range seen {
		if mount.Destination == "/aic-launcher" {
			continue
		}
		extra[mount.Destination] = mount
	}
	for _, entry := range entries {
		mount, ok := extra[entry.Destination]
		if !ok {
			return false
		}
		delete(extra, entry.Destination)
		if mount.Source != entry.Source || mount.RW == (entry.ReadOnly == 1) {
			return false
		}
		if !strings.Contains(mount.Propagation, "rprivate") || strings.Contains(mount.Propagation, "shared") {
			return false
		}
		var st unix.Stat_t
		if err := unix.Stat(entry.Source, &st); err != nil {
			return false
		}
		if int64(st.Dev) != entry.PayloadDev || int64(st.Ino) != entry.PayloadIno {
			return false
		}
	}
	return len(extra) == 0
}
