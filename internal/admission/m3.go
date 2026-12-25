package admission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const (
	opSetConfig = "SET_CONFIG"
	opStart     = "START"
	opStop      = "STOP"
	opRecreate  = "RECREATE"
	opDelete    = "DELETE"
	opCancelJob = "CANCEL_JOB"
)

// Durations are the three termination values the daemon was started with.
type Durations struct {
	JobCancel   time.Duration
	RuntimeStop time.Duration
	Verify      time.Duration
}

// SetConfig stores desired limits. A live generation keeps its snapshot until recreate.
func (s *Service) SetConfig(ctx context.Context, key, projectID, name, image string, cpu, memory, pids int64) (sqlcgen.Environment, error) {
	if err := requireLimits(image, cpu, memory, pids); err != nil {
		return sqlcgen.Environment{}, err
	}
	env, err := s.envByName(ctx, projectID, name)
	if err != nil {
		return sqlcgen.Environment{}, err
	}
	req := &apiv1.OperationRequest{
		OperationType: opSetConfig, ProjectId: projectID, Name: name, TargetId: env.ID,
		Image: image, CpuMillis: cpu, MemoryBytes: memory, Pids: pids,
	}
	if err := s.record(ctx, env.ProjectID, key, env.ID, req, func(q *sqlcgen.Queries, _ string) error {
		rows, err := q.UpdateEnvironmentConfig(ctx, sqlcgen.UpdateEnvironmentConfigParams{
			DesiredImage: &image, DesiredCpuMillis: &cpu, DesiredMemoryBytes: &memory, DesiredPids: &pids,
			ID: env.ID, DesiredRevision: env.DesiredRevision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return q.CarryEnvironmentStart(ctx, sqlcgen.CarryEnvironmentStartParams{
			EnvironmentID: env.ID, DesiredRevision: env.DesiredRevision,
		})
	}); err != nil {
		return sqlcgen.Environment{}, err
	}
	return s.DB.Queries().GetEnvironment(ctx, env.ID)
}

// startAgain reports whether a start request needs a new desired revision. A
// runtime that ended by itself is still desired RUNNING, and the ADR-0011 start
// rule waits for a new revision.
func startAgain(env sqlcgen.Environment) bool {
	if env.DesiredState != lifecycle.DesiredRunning {
		return true
	}
	switch lifecycle.EnvState(env.ObservedState) {
	case lifecycle.EnvStopped, lifecycle.EnvError, lifecycle.EnvUnknown:
		return true
	}
	return false
}

// Start records desired RUNNING. It does not replace the current generation.
// A non-released runtime allocation is reused, so a later start does not
// enqueue a second charge. SetConfig still does not resize a live generation.
func (s *Service) Start(ctx context.Context, key, projectID, name string) (sqlcgen.Environment, error) {
	env, err := s.envByName(ctx, projectID, name)
	if err != nil {
		return sqlcgen.Environment{}, err
	}
	req := &apiv1.OperationRequest{OperationType: opStart, ProjectId: projectID, Name: name, TargetId: env.ID, DesiredState: lifecycle.DesiredRunning}
	if err := s.record(ctx, env.ProjectID, key, env.ID, req, func(q *sqlcgen.Queries, operationID string) error {
		charged, err := chargedRuntimeAllocations(ctx, q, env.ID)
		if err != nil {
			return err
		}
		if startAgain(env) {
			rows, err := q.UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
				DesiredState: lifecycle.DesiredRunning, ID: env.ID, DesiredRevision: env.DesiredRevision,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
		}
		if len(charged) > 0 {
			return nil
		}
		return s.enqueueRuntime(ctx, q, env, operationID, key)
	}); err != nil {
		return sqlcgen.Environment{}, err
	}
	if err := s.Schedule(ctx); err != nil {
		return sqlcgen.Environment{}, err
	}
	return s.DB.Queries().GetEnvironment(ctx, env.ID)
}

func (s *Service) enqueueRuntime(ctx context.Context, q *sqlcgen.Queries, env sqlcgen.Environment, operationID, key string) error {
	if env.DesiredCpuMillis == nil || env.DesiredMemoryBytes == nil || env.DesiredPids == nil {
		return nil
	}
	id := env.ID
	return s.enqueue(ctx, q, QueueRuntime, env.ProjectID, &id, nil, operationID, key, Demand{
		CPU: *env.DesiredCpuMillis, Memory: *env.DesiredMemoryBytes, Pids: *env.DesiredPids,
	})
}

// Stop records desired STOPPED, authorizes stopping when that transition is legal,
// and stores the termination record for an active job.
func (s *Service) Stop(ctx context.Context, key, projectID, name string, durations Durations) (sqlcgen.Environment, error) {
	return s.stopOrDelete(ctx, key, projectID, name, lifecycle.DesiredStopped, durations)
}

// Delete records desired DELETED and the same termination intent as Stop.
func (s *Service) Delete(ctx context.Context, key, projectID, name string, durations Durations) (sqlcgen.Environment, error) {
	return s.stopOrDelete(ctx, key, projectID, name, lifecycle.DesiredDeleted, durations)
}

// Recreate stores new limits and a recreate operation. The current generation stays until it is retired.
func (s *Service) Recreate(ctx context.Context, key, projectID, name, image string, cpu, memory, pids int64) (sqlcgen.Environment, error) {
	if err := requireLimits(image, cpu, memory, pids); err != nil {
		return sqlcgen.Environment{}, err
	}
	env, err := s.envByName(ctx, projectID, name)
	if err != nil {
		return sqlcgen.Environment{}, err
	}
	req := &apiv1.OperationRequest{
		OperationType: opRecreate, ProjectId: projectID, Name: name, TargetId: env.ID,
		Image: image, CpuMillis: cpu, MemoryBytes: memory, Pids: pids, DesiredState: lifecycle.DesiredRunning,
	}
	if err := s.record(ctx, env.ProjectID, key, env.ID, req, func(q *sqlcgen.Queries, operationID string) error {
		rows, err := q.UpdateEnvironmentConfig(ctx, sqlcgen.UpdateEnvironmentConfigParams{
			DesiredImage: &image, DesiredCpuMillis: &cpu, DesiredMemoryBytes: &memory, DesiredPids: &pids,
			ID: env.ID, DesiredRevision: env.DesiredRevision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		fresh, err := q.GetEnvironment(ctx, env.ID)
		if err != nil {
			return err
		}
		if fresh.DesiredState != lifecycle.DesiredRunning {
			rows, err = q.UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
				DesiredState: lifecycle.DesiredRunning, ID: env.ID, DesiredRevision: fresh.DesiredRevision,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
			fresh, err = q.GetEnvironment(ctx, env.ID)
			if err != nil {
				return err
			}
		}
		// Recreate retires the current generation. Runtime stopped is legal
		// only from STOPPING, so a running environment must authorize stop.
		if fresh.ObservedState == string(lifecycle.EnvRunning) {
			decision := lifecycle.ApplyEnv(lifecycle.EnvState(fresh.ObservedState), lifecycle.EnvInput{Kind: lifecycle.EnvStopAuthorized})
			if decision.Class != lifecycle.Valid {
				return fmt.Errorf("recreate from %s: %w", fresh.ObservedState, ErrRejected)
			}
			rows, err = q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
				ObservedState: decision.Next, ID: fresh.ID,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
		}
		if err := s.recordDrain(ctx, q, operationID, env.ID); err != nil {
			return err
		}
		return s.enqueueRuntime(ctx, q, fresh, operationID, key)
	}); err != nil {
		return sqlcgen.Environment{}, err
	}
	if err := s.Schedule(ctx); err != nil {
		return sqlcgen.Environment{}, err
	}
	return s.DB.Queries().GetEnvironment(ctx, env.ID)
}

// CancelJob records cancellation intent and the immutable termination row.
// It does not change the environment desired state.
func (s *Service) CancelJob(ctx context.Context, key, jobID string, durations Durations) (sqlcgen.Job, error) {
	if err := requireDurations(durations); err != nil {
		return sqlcgen.Job{}, err
	}
	job, err := s.DB.Queries().GetJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlcgen.Job{}, ErrNotFound
		}
		return sqlcgen.Job{}, err
	}
	req := &apiv1.OperationRequest{OperationType: opCancelJob, TargetId: jobID, EnvironmentId: job.EnvironmentID}
	err = s.record(ctx, job.ProjectID, key, jobID, req, func(q *sqlcgen.Queries, operationID string) error {
		return s.terminateJob(ctx, q, operationID, job, "CANCEL", durations)
	})
	if err != nil {
		return sqlcgen.Job{}, err
	}
	if err := journal.Hit("after_termination_intent"); err != nil {
		return sqlcgen.Job{}, err
	}
	return s.DB.Queries().GetJob(ctx, jobID)
}

func (s *Service) stopOrDelete(ctx context.Context, key, projectID, name, desired string, durations Durations) (sqlcgen.Environment, error) {
	if err := requireDurations(durations); err != nil {
		return sqlcgen.Environment{}, err
	}
	env, err := s.envByName(ctx, projectID, name)
	if err != nil {
		return sqlcgen.Environment{}, err
	}
	opType := opStop
	if desired == lifecycle.DesiredDeleted {
		opType = opDelete
	}
	req := &apiv1.OperationRequest{OperationType: opType, ProjectId: projectID, Name: name, TargetId: env.ID, DesiredState: desired}
	err = s.record(ctx, env.ProjectID, key, env.ID, req, func(q *sqlcgen.Queries, operationID string) error {
		current, err := q.GetEnvironment(ctx, env.ID)
		if err != nil {
			return err
		}
		if current.DesiredState != desired {
			rows, err := q.UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
				DesiredState: desired, ID: current.ID, DesiredRevision: current.DesiredRevision,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
		}
		if current.ObservedState == string(lifecycle.EnvRunning) {
			decision := lifecycle.ApplyEnv(lifecycle.EnvState(current.ObservedState), lifecycle.EnvInput{Kind: lifecycle.EnvStopAuthorized})
			if decision.Class != lifecycle.Valid {
				return fmt.Errorf("stop from %s: %w", current.ObservedState, ErrRejected)
			}
			rows, err := q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
				ObservedState: decision.Next, ID: current.ID,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
		}
		if err := s.recordDrain(ctx, q, operationID, current.ID); err != nil {
			return err
		}
		job, err := q.GetActiveJob(ctx, current.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.terminateJob(ctx, q, operationID, job, "CANCEL", durations)
	})
	if err != nil {
		return sqlcgen.Environment{}, err
	}
	if err := journal.Hit("after_termination_intent"); err != nil {
		return sqlcgen.Environment{}, err
	}
	// A waiting start is not a charge yet. Cancel it before the next schedule
	// pass, or freeing another environment admits this one after it was deleted.
	if err := s.CancelWaiting(ctx, env.ProjectID, env.ID, ""); err != nil {
		return sqlcgen.Environment{}, err
	}
	return s.DB.Queries().GetEnvironment(ctx, env.ID)
}

func (s *Service) recordDrain(ctx context.Context, q *sqlcgen.Queries, operationID, environmentID string) error {
	if s.DrainDeadline <= 0 {
		return nil
	}
	runtimeGen := int64(1)
	if runtime, err := q.GetLatestRuntime(ctx, environmentID); err == nil {
		runtimeGen = runtime.Generation
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := s.Now().UTC()
	_, err := q.GetExposureDrainByOperation(ctx, operationID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return q.InsertExposureDrain(ctx, sqlcgen.InsertExposureDrainParams{
		OperationID: operationID, EnvironmentID: environmentID, RuntimeGeneration: runtimeGen, Mode: "PLANNED",
		DrainDeadlineMs: s.DrainDeadline.Milliseconds(), DrainDeadlineAt: now.Add(s.DrainDeadline).Format(time.RFC3339Nano),
		CreatedAt: now.Format(time.RFC3339Nano),
	})
}

func (s *Service) terminateJob(ctx context.Context, q *sqlcgen.Queries, operationID string, job sqlcgen.Job, reason string, durations Durations) error {
	if _, err := q.GetTerminationByJob(ctx, job.ID); err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	decision := lifecycle.ApplyJob(lifecycle.JobState(job.Status), lifecycle.JobInput{Kind: lifecycle.JobCancelRequested})
	if decision.Class != lifecycle.Valid {
		return fmt.Errorf("cancel from %s: %w", job.Status, ErrRejected)
	}
	now := s.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: decision.Next, TerminationReason: job.TerminationReason, ExitCode: job.ExitCode,
		StartedAt: job.StartedAt, FinishedAt: job.FinishedAt, ID: job.ID, Revision: job.Revision,
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		return journal.ErrStale
	}
	cancelAt := now.Add(durations.JobCancel).Format(time.RFC3339Nano)
	stopAt := now.Add(durations.JobCancel + durations.RuntimeStop).Format(time.RFC3339Nano)
	verifyAt := now.Add(durations.JobCancel + durations.RuntimeStop + durations.Verify).Format(time.RFC3339Nano)
	return q.InsertTermination(ctx, sqlcgen.InsertTerminationParams{
		OperationID: operationID, JobID: job.ID, Reason: reason,
		JobCancelGraceMs: durations.JobCancel.Milliseconds(), RuntimeStopGraceMs: durations.RuntimeStop.Milliseconds(),
		TerminationVerifyMs: durations.Verify.Milliseconds(),
		JobCancelDeadline:   cancelAt, RuntimeStopDeadline: stopAt, VerifyDeadline: verifyAt, CreatedAt: stamp,
	})
}

func (s *Service) record(ctx context.Context, projectID, key, targetID string, req *apiv1.OperationRequest, write func(*sqlcgen.Queries, string) error) error {
	if key == "" {
		return fmt.Errorf("idempotency key is required: %w", ErrRejected)
	}
	fp, payload, err := encode(req)
	if err != nil {
		return err
	}
	operationID := s.NewID()
	return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		existing, err := q.GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: scopeProject, ScopeID: projectID, IdempotencyKey: key,
		})
		if err == nil {
			if !bytesEqual(existing.Fingerprint, fp) {
				return journal.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := s.Now().UTC().Format(time.RFC3339Nano)
		state := string(lifecycle.OpSucceeded)
		if req.GetOperationType() == opRecreate {
			state = string(lifecycle.OpExecuting)
		}
		if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: operationID, ScopeType: scopeProject, ScopeID: projectID, IdempotencyKey: key,
			Fingerprint: fp, Payload: payload, State: state,
			OperationType: req.GetOperationType(), TargetID: targetID, Revision: 1, CreatedAt: now,
		}); err != nil {
			return err
		}
		return write(q, operationID)
	})
}

func (s *Service) envByName(ctx context.Context, projectID, name string) (sqlcgen.Environment, error) {
	if projectID == "" || name == "" {
		return sqlcgen.Environment{}, fmt.Errorf("project and name are required: %w", ErrRejected)
	}
	env, err := s.DB.Queries().GetEnvironmentByName(ctx, sqlcgen.GetEnvironmentByNameParams{ProjectID: projectID, Name: name})
	if errors.Is(err, sql.ErrNoRows) {
		return sqlcgen.Environment{}, ErrNotFound
	}
	return env, err
}

func requireLimits(image string, cpu, memory, pids int64) error {
	if image == "" || cpu <= 0 || memory <= 0 || pids <= 0 {
		return fmt.Errorf("image and limits are required: %w", ErrRejected)
	}
	return nil
}

func requireDurations(d Durations) error {
	if d.JobCancel < 0 || d.RuntimeStop < 0 || d.Verify <= 0 {
		return fmt.Errorf("termination durations are required: %w", ErrRejected)
	}
	return nil
}

// EnvironmentByName returns the live environment with that stored name.
func (s *Service) EnvironmentByName(ctx context.Context, projectID, name string) (sqlcgen.Environment, error) {
	return s.envByName(ctx, projectID, name)
}

// ActiveJob returns the non-terminal job, if one occupies the slot.
func (s *Service) ActiveJob(ctx context.Context, environmentID string) (sqlcgen.Job, bool, error) {
	job, err := s.DB.Queries().GetActiveJob(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlcgen.Job{}, false, nil
	}
	if err != nil {
		return sqlcgen.Job{}, false, err
	}
	return job, true, nil
}

// JobLaunchSpec decodes the stored command.
func JobLaunchSpec(job sqlcgen.Job) (*apiv1.LaunchSpec, error) {
	if len(job.LaunchSpec) == 0 {
		return nil, fmt.Errorf("job has no launch spec: %w", ErrRejected)
	}
	var spec apiv1.LaunchSpec
	if err := proto.Unmarshal(job.LaunchSpec, &spec); err != nil {
		return nil, err
	}
	return &spec, nil
}
