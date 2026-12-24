package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

// FirstStart retires restored physical state. Every step can be repeated.
type FirstStart struct {
	DB           *store.DB
	Docker       Docker
	StorageRoot  string
	Quotas       storage.QuotaControl
	EnsurePolicy func(context.Context) error
	Now          func() time.Time
	NewID        func() string
}

// Run retires old authority if a restore is pending. Admission stays closed until it returns.
func (f *FirstStart) Run(ctx context.Context) error {
	state, err := f.DB.Queries().GetRestoreState(ctx)
	if err != nil {
		return err
	}
	if state.Pending == 0 {
		return nil
	}
	if err := f.confirmGone(ctx); err != nil {
		return err
	}
	if err := journal.Hit("after_restore_authority"); err != nil {
		return err
	}
	exportID := ""
	if state.ExportID != nil {
		exportID = *state.ExportID
	}
	if err := f.cancelWaiting(ctx, exportID); err != nil {
		return err
	}
	if err := f.retireRuntime(ctx); err != nil {
		return err
	}
	if err := f.retireExposure(ctx); err != nil {
		return err
	}
	if err := f.retireNetworks(ctx); err != nil {
		return err
	}
	if err := f.checkQuotas(ctx); err != nil {
		return err
	}
	if f.EnsurePolicy != nil {
		if err := f.EnsurePolicy(ctx); err != nil {
			return err
		}
	}
	_, err = f.DB.Queries().ClearRestorePending(ctx, f.stamp())
	return err
}

func (f *FirstStart) confirmGone(ctx context.Context) error {
	if f.Docker == nil {
		return fmt.Errorf("Docker is unavailable: %w", ErrRejected)
	}
	found, err := f.Docker.ListAIC(ctx)
	if err != nil {
		return err
	}
	if len(found) > 0 {
		return fmt.Errorf("labelled container %s is still present: %w", found[0].ID, ErrRejected)
	}
	rows, err := f.DB.Queries().ListRuntimeInstances(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		for _, id := range []*string{row.ContainerID, row.SidecarContainerID} {
			if id == nil || *id == "" {
				continue
			}
			_, err := f.Docker.Inspect(ctx, *id)
			if err == nil {
				return fmt.Errorf("container %s is still present: %w", *id, ErrRejected)
			}
			if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

func (f *FirstStart) cancelWaiting(ctx context.Context, exportID string) error {
	now := f.stamp()
	jobs, err := f.DB.Queries().ListJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.Status != string(lifecycle.JobPending) {
			continue
		}
		payload, err := proto.Marshal(&apiv1.OperationRequest{
			OperationType: "CANCEL_JOB", TargetId: job.ID, ProjectId: job.ProjectID, RestoreExportId: exportID,
		})
		if err != nil {
			return err
		}
		_, err = f.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: "PROJECT", ScopeID: job.ProjectID, IdempotencyKey: "restore-cancel-" + job.ID,
		})
		if errors.Is(err, sql.ErrNoRows) {
			if err := f.DB.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
				ID: f.id(), ScopeType: "PROJECT", ScopeID: job.ProjectID, IdempotencyKey: "restore-cancel-" + job.ID,
				Fingerprint: payload, Payload: payload, State: string(lifecycle.OpSucceeded),
				OperationType: "CANCEL_JOB", TargetID: job.ID, Revision: 1, CreatedAt: now,
			}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		decision := lifecycle.ApplyJob(lifecycle.JobPending, lifecycle.JobInput{Kind: lifecycle.JobCancelVerified})
		if decision.Class != lifecycle.Valid {
			return fmt.Errorf("job %s cannot be canceled", job.ID)
		}
		reason := "CANCEL"
		if _, err := f.DB.Queries().UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
			Status: decision.Next, TerminationReason: &reason, FinishedAt: &now, ID: job.ID, Revision: job.Revision,
		}); err != nil {
			return err
		}
	}
	waiting, err := f.DB.Queries().ListWaitingAdmissionRequests(ctx)
	if err != nil {
		return err
	}
	for _, row := range waiting {
		if _, err := f.DB.Queries().UpdateAdmissionClass(ctx, sqlcgen.UpdateAdmissionClassParams{
			Class: "CANCELED", ID: row.ID, Class_2: row.Class,
		}); err != nil {
			return err
		}
	}
	ops, err := f.DB.Queries().ListOperations(ctx)
	if err != nil {
		return err
	}
	for _, op := range ops {
		if op.State != string(lifecycle.OpPending) {
			continue
		}
		decision := lifecycle.ApplyJournal(lifecycle.OpPending, lifecycle.OpWithdraw)
		if decision.Class != lifecycle.Valid {
			return fmt.Errorf("operation %s cannot abort", op.ID)
		}
		if _, err := f.DB.Queries().UpdateOperationState(ctx, sqlcgen.UpdateOperationStateParams{
			State: decision.Next, ID: op.ID, Revision: op.Revision,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (f *FirstStart) retireRuntime(ctx context.Context) error {
	now := f.stamp()
	runtimes, err := f.DB.Queries().ListRuntimeInstances(ctx)
	if err != nil {
		return err
	}
	for _, runtime := range runtimes {
		if err := f.DB.Queries().DetachMountInstances(ctx, sqlcgen.DetachMountInstancesParams{
			ObservedAt: now, RuntimeInstanceID: runtime.ID,
		}); err != nil {
			return err
		}
	}
	allocs, err := f.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil {
		return err
	}
	for _, row := range allocs {
		if err := f.releaseAllocation(ctx, row); err != nil {
			return err
		}
	}
	envs, err := f.DB.Queries().ListEnvironments(ctx)
	if err != nil {
		return err
	}
	for _, env := range envs {
		if env.ObservedState == string(lifecycle.EnvStopped) {
			decision := lifecycle.ApplyEnv(lifecycle.EnvStopped, lifecycle.EnvInput{Kind: lifecycle.EnvRuntimeRemoved})
			if decision.Class != lifecycle.Valid {
				return fmt.Errorf("environment %s cannot become ABSENT", env.ID)
			}
			if _, err := f.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
				ObservedState: decision.Next, ID: env.ID,
			}); err != nil {
				return err
			}
		}
		latest, err := f.DB.Queries().GetLatestRuntime(ctx, env.ID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := f.DB.Queries().GetMountPlan(ctx, latest.ID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		if latest.ContainerID != nil && *latest.ContainerID != "" {
			continue
		}
		if err := f.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
			ID: f.id(), EnvironmentID: env.ID, ProjectID: env.ProjectID,
			Generation: latest.Generation + 1, CreatedAt: now,
		}); err != nil {
			return err
		}
	}
	return f.retireAttachments(ctx)
}

func (f *FirstStart) releaseAllocation(ctx context.Context, row sqlcgen.RuntimeAllocation) error {
	state := lifecycle.AllocState(row.State)
	steps := []lifecycle.AllocEvent{}
	switch state {
	case lifecycle.AllocActive:
		steps = []lifecycle.AllocEvent{lifecycle.AllocRetire, lifecycle.AllocReleasedEv}
	case lifecycle.AllocReleasing:
		steps = []lifecycle.AllocEvent{lifecycle.AllocReleasedEv}
	case lifecycle.AllocReconciling:
		steps = []lifecycle.AllocEvent{lifecycle.AllocAbsent, lifecycle.AllocReleasedEv}
	case lifecycle.AllocBlocked:
		steps = []lifecycle.AllocEvent{lifecycle.AllocAbsent, lifecycle.AllocReleasedEv}
	case lifecycle.AllocReserved, lifecycle.AllocProvisioning:
		return fmt.Errorf("allocation %s is %s", row.ID, row.State)
	}
	for _, event := range steps {
		decision := lifecycle.ApplyAllocation(state, event)
		if decision.Class != lifecycle.Valid && decision.Class != lifecycle.Duplicate {
			return fmt.Errorf("allocation %s cannot %s from %s", row.ID, event, state)
		}
		if decision.Class == lifecycle.Duplicate {
			continue
		}
		if _, err := f.DB.Queries().UpdateRuntimeAllocationState(ctx, sqlcgen.UpdateRuntimeAllocationStateParams{
			State: decision.Next, ID: row.ID, State_2: string(state),
		}); err != nil {
			return err
		}
		state = lifecycle.AllocState(decision.Next)
	}
	return nil
}

func (f *FirstStart) retireAttachments(ctx context.Context) error {
	rows, err := f.DB.Queries().ListNetworkAttachments(ctx)
	if err != nil {
		return err
	}
	now := f.stamp()
	for _, row := range rows {
		if err := retireAttachment(ctx, f.DB.Queries(), row, now); err != nil {
			return err
		}
		if err := retireEndpoint(ctx, f.DB.Queries(), row.EnvironmentID, now); err != nil {
			return err
		}
	}
	return nil
}

func retireAttachment(ctx context.Context, q *sqlcgen.Queries, row sqlcgen.NetworkAttachment, now string) error {
	auth := network.Authorization(row.Authorization)
	if auth == network.AuthPending {
		next, ok := network.ApplyAuthorization(auth, network.EvAuthUncertain)
		if !ok {
			return fmt.Errorf("attachment %s authorization", row.ID)
		}
		if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
			Authorization: string(next), PolicyGeneration: row.PolicyGeneration, VerifiedAt: now,
			ID: row.ID, Authorization_2: row.Authorization,
		}); err != nil {
			return err
		}
		auth = next
		row.Authorization = string(next)
	}
	if auth == network.AuthAuthorized || auth == network.AuthUnknown {
		next, ok := network.ApplyAuthorization(auth, network.EvAuthRevoke)
		if !ok {
			return fmt.Errorf("attachment %s cannot revoke", row.ID)
		}
		if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
			Authorization: string(next), PolicyGeneration: row.PolicyGeneration, VerifiedAt: now,
			ID: row.ID, Authorization_2: row.Authorization,
		}); err != nil {
			return err
		}
		auth = next
		row.Authorization = string(next)
	}
	if auth == network.AuthRevoking {
		next, ok := network.ApplyAuthorization(auth, network.EvAuthAbsent)
		if !ok {
			return fmt.Errorf("attachment %s cannot finish revoke", row.ID)
		}
		if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
			Authorization: string(next), PolicyGeneration: row.PolicyGeneration, VerifiedAt: now,
			ID: row.ID, Authorization_2: row.Authorization,
		}); err != nil {
			return err
		}
	}
	state := network.AttachmentState(row.State)
	if state == network.DetachedVerified {
		return nil
	}
	if state != network.AttachUnknown && state != network.Detaching {
		if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
			State: string(network.AttachUnknown), ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
		state = network.AttachUnknown
		row.State = string(network.AttachUnknown)
	}
	if state == network.Detaching {
		next, ok := network.ApplyAttachment(state, network.EvAttachVerified)
		if !ok {
			return fmt.Errorf("attachment %s cannot detach", row.ID)
		}
		_, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
			State: string(next), ID: row.ID, State_2: row.State,
		})
		return err
	}
	next, ok := network.ApplyAttachment(network.AttachUnknown, network.EvAttachGone)
	if !ok {
		return fmt.Errorf("attachment %s cannot record absence", row.ID)
	}
	_, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{
		State: string(next), ID: row.ID, State_2: string(network.AttachUnknown),
	})
	return err
}

func retireEndpoint(ctx context.Context, q *sqlcgen.Queries, environmentID, now string) error {
	def, err := q.GetServiceDefinitionByEnvironment(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	endpoint, err := q.GetServiceEndpointByDefinition(ctx, def.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = q.UpdateServiceEndpointObservationState(ctx, sqlcgen.UpdateServiceEndpointObservationStateParams{
		Observation: "STOPPED", UpdatedAt: now, ID: endpoint.ID,
	})
	return err
}

func (f *FirstStart) retireExposure(ctx context.Context) error {
	routes, err := f.DB.Queries().ListLiveExposureRoutes(ctx)
	if err != nil {
		return err
	}
	for _, row := range routes {
		if row.State == string("UNKNOWN") {
			continue
		}
		if _, err := f.DB.Queries().UpdateRouteState(ctx, sqlcgen.UpdateRouteStateParams{
			State: "UNKNOWN", ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
	}
	grants, err := f.DB.Queries().ListLiveGatewayGrants(ctx)
	if err != nil {
		return err
	}
	for _, row := range grants {
		if row.State == "UNKNOWN" {
			continue
		}
		if _, err := f.DB.Queries().UpdateGrantState(ctx, sqlcgen.UpdateGrantStateParams{
			State: "UNKNOWN", ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
	}
	listeners, err := f.DB.Queries().ListLiveListenerReservations(ctx)
	if err != nil {
		return err
	}
	for _, row := range listeners {
		if row.State == "UNKNOWN" {
			continue
		}
		if _, err := f.DB.Queries().UpdateListenerState(ctx, sqlcgen.UpdateListenerStateParams{
			State: "UNKNOWN", ID: row.ID, State_2: row.State,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (f *FirstStart) retireNetworks(ctx context.Context) error {
	rows, err := f.DB.Queries().ListNetworkResources(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.State == string(network.Deleted) || row.State == string(network.RecoveryRequired) {
			continue
		}
		next, ok := network.ApplyNetwork(network.State(row.State), network.EvAmbiguous)
		if !ok || next != network.RecoveryRequired {
			return fmt.Errorf("network %s cannot move to RECOVERY_REQUIRED from %s", row.ID, row.State)
		}
		if _, err := f.DB.Queries().RecoverNetworkResource(ctx, sqlcgen.RecoverNetworkResourceParams{
			ID: row.ID, State: row.State,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (f *FirstStart) checkQuotas(ctx context.Context) error {
	if f.Quotas == nil || f.StorageRoot == "" {
		return nil
	}
	rows, err := f.DB.Queries().ListChargedStorageReservations(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		got, err := f.Quotas.GetProject(f.StorageRoot, uint32(row.XfsProjid))
		if err != nil {
			continue
		}
		if got.Bytes != uint64(row.ByteQuota) || got.Inodes != uint64(row.InodeQuota) {
			return fmt.Errorf("quota for project id %d does not match: %w", row.XfsProjid, ErrRejected)
		}
	}
	return nil
}

func (f *FirstStart) stamp() string {
	if f.Now == nil {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	return f.Now().UTC().Format(time.RFC3339Nano)
}

func (f *FirstStart) id() string {
	if f.NewID != nil {
		return f.NewID()
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}
