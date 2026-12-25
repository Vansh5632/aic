// Package admission commits job and environment requests. It does not open Docker.
package admission

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mattn/go-sqlite3"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const (
	opCreateWorkspace   = "CREATE_WORKSPACE"
	opCreateProject     = "CREATE_PROJECT"
	opCreateEnvironment = "CREATE_ENVIRONMENT"
	opSubmitJob         = "SUBMIT_JOB"
	scopePlatform       = "PLATFORM"
	scopeWorkspace      = "WORKSPACE"
	scopeProject        = "PROJECT"
	platformScopeID     = "platform"
)

// ErrRejected is an admission or lifecycle refusal.
var ErrRejected = errors.New("rejected")

// ErrNotFound is a missing record.
var ErrNotFound = errors.New("not found")

// ErrAlreadyExists is a live environment name that the project already uses.
var ErrAlreadyExists = errors.New("already exists")

// ProjectIdentities allocates a container user and group when remap is enabled.
type ProjectIdentities struct {
	Remap   bool
	UIDBase uint32
	GIDBase uint32
	Count   uint32
}

// Service commits catalog and job records.
type Service struct {
	DB            *store.DB
	Now           func() time.Time
	NewID         func() string
	Durations     Durations
	DrainDeadline time.Duration
	Identities    *ProjectIdentities
	// FirewallReady reports whether the host firewall was rebuilt since aicd
	// started. A saved VERIFIED policy says nothing about this boot.
	FirewallReady func() bool
	mu            sync.Mutex
	pressure      string
}

// New returns a service with random IDs and the current time.
func New(db *store.DB) *Service {
	return &Service{DB: db, Now: time.Now, NewID: newID}
}

func (s *Service) tx() journal.Tx {
	return func(ctx context.Context, fn func(journal.Queries) error) error {
		return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
			if err := store.RequireOpen(ctx, q); err != nil {
				return err
			}
			return fn(q)
		})
	}
}

// CreateWorkspace records a workspace. A repeated key with the same request returns the original row.
func (s *Service) CreateWorkspace(ctx context.Context, key, name string) (sqlcgen.Workspace, error) {
	if key == "" || name == "" {
		return sqlcgen.Workspace{}, fmt.Errorf("workspace name and idempotency key are required: %w", ErrRejected)
	}
	id := s.NewID()
	req := &apiv1.OperationRequest{OperationType: opCreateWorkspace, Name: name}
	op, created, err := s.begin(ctx, scopePlatform, platformScopeID, key, id, req)
	if err != nil {
		return sqlcgen.Workspace{}, err
	}
	if err := s.finish(ctx, &op, created); err != nil {
		return sqlcgen.Workspace{}, err
	}
	return s.DB.Queries().GetWorkspace(ctx, op.TargetID)
}

// CreateProject records a project inside a workspace.
func (s *Service) CreateProject(ctx context.Context, key, workspaceID, name string) (sqlcgen.Project, error) {
	if key == "" || workspaceID == "" || name == "" {
		return sqlcgen.Project{}, fmt.Errorf("project fields are required: %w", ErrRejected)
	}
	if _, err := s.DB.Queries().GetWorkspace(ctx, workspaceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlcgen.Project{}, ErrNotFound
		}
		return sqlcgen.Project{}, err
	}
	id := s.NewID()
	req := &apiv1.OperationRequest{OperationType: opCreateProject, WorkspaceId: workspaceID, Name: name}
	op, created, err := s.begin(ctx, scopeWorkspace, workspaceID, key, id, req)
	if err != nil {
		return sqlcgen.Project{}, err
	}
	if err := s.finish(ctx, &op, created); err != nil {
		return sqlcgen.Project{}, err
	}
	return s.DB.Queries().GetProject(ctx, op.TargetID)
}

// CreateEnvironment records an environment in the stopped, absent state.
func (s *Service) CreateEnvironment(ctx context.Context, key, projectID, name string) (sqlcgen.Environment, error) {
	if key == "" || projectID == "" || name == "" {
		return sqlcgen.Environment{}, fmt.Errorf("environment fields are required: %w", ErrRejected)
	}
	project, err := s.DB.Queries().GetProject(ctx, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlcgen.Environment{}, ErrNotFound
		}
		return sqlcgen.Environment{}, err
	}
	id := s.NewID()
	req := &apiv1.OperationRequest{
		OperationType: opCreateEnvironment, ProjectId: projectID,
		WorkspaceId: project.WorkspaceID, Name: name, DesiredState: "STOPPED",
	}
	op, created, err := s.begin(ctx, scopeProject, projectID, key, id, req)
	if err != nil {
		return sqlcgen.Environment{}, err
	}
	if err := s.finish(ctx, &op, created); err != nil {
		return sqlcgen.Environment{}, err
	}
	return s.DB.Queries().GetEnvironment(ctx, op.TargetID)
}

// SubmitJob reserves the single slot. A stopped environment moves to desired RUNNING
// in the same transaction. The job stays PENDING.
func (s *Service) SubmitJob(ctx context.Context, key, environmentID string, spec *apiv1.LaunchSpec, logMaxBytes int64) (sqlcgen.Job, error) {
	if s.currentPressure() == PressureCritical {
		return sqlcgen.Job{}, fmt.Errorf("host pressure is critical: %w", ErrRejected)
	}
	if key == "" || environmentID == "" {
		return sqlcgen.Job{}, fmt.Errorf("job fields are required: %w", ErrRejected)
	}
	if spec != nil || logMaxBytes != 0 {
		if spec == nil || len(spec.GetArgv()) == 0 || logMaxBytes <= 0 {
			return sqlcgen.Job{}, fmt.Errorf("launch spec and log_max_bytes are required: %w", ErrRejected)
		}
	}
	id := s.NewID()
	req := &apiv1.OperationRequest{
		OperationType: opSubmitJob, EnvironmentId: environmentID,
		LaunchSpec: spec, LogMaxBytes: logMaxBytes,
	}
	fp, payload, err := encode(req)
	if err != nil {
		return sqlcgen.Job{}, err
	}
	var job sqlcgen.Job
	err = s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		env, err := q.GetEnvironment(ctx, environmentID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if env.DesiredState == "DELETED" {
			return fmt.Errorf("environment is deleted: %w", ErrRejected)
		}
		if !lifecycle.AdmissionAllowed(lifecycle.EnvState(env.ObservedState)) {
			return fmt.Errorf("observed state %s: %w", env.ObservedState, ErrRejected)
		}
		if err := runtimeAdmitted(ctx, q, environmentID, 0, false); err != nil {
			return err
		}
		existing, err := q.GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: scopeProject, ScopeID: env.ProjectID, IdempotencyKey: key,
		})
		if err == nil {
			if !bytesEqual(existing.Fingerprint, fp) {
				return journal.ErrConflict
			}
			job, err = q.GetJob(ctx, existing.TargetID)
			return err
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := s.supervisorAllowsSubmit(ctx, q, env); err != nil {
			return err
		}
		if startAgain(env) {
			rows, err := q.UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
				DesiredState: "RUNNING", ID: env.ID, DesiredRevision: env.DesiredRevision,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
		}
		now := s.Now().UTC().Format(time.RFC3339Nano)
		if err := q.InsertJob(ctx, sqlcgen.InsertJobParams{
			ID: id, EnvironmentID: env.ID, ProjectID: env.ProjectID, Status: string(lifecycle.JobPending),
			Revision: 1, CreatedAt: now,
		}); err != nil {
			if jobSlotTaken(err) {
				return fmt.Errorf("reserve job slot: %w", ErrRejected)
			}
			return fmt.Errorf("reserve job slot: %w", err)
		}
		if spec != nil {
			blob, err := proto.Marshal(spec)
			if err != nil {
				return err
			}
			if err := q.SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{
				LaunchSpec: blob, LogMaxBytes: &logMaxBytes, ID: id,
			}); err != nil {
				return err
			}
		}
		if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
			ID: s.NewID(), ScopeType: scopeProject, ScopeID: env.ProjectID, IdempotencyKey: key,
			Fingerprint: fp, Payload: payload, State: string(lifecycle.OpSucceeded),
			OperationType: opSubmitJob, TargetID: id, Revision: 1, CreatedAt: now,
		}); err != nil {
			return err
		}
		job, err = q.GetJob(ctx, id)
		return err
	})
	return job, err
}

// AuthorizeLaunch moves a pending job to STARTING and stores its attempt.
// It does not start a container. A second call is rejected because the job is no longer pending.
func (s *Service) AuthorizeLaunch(ctx context.Context, jobID, attemptID string) (sqlcgen.Attempt, error) {
	if jobID == "" || attemptID == "" {
		return sqlcgen.Attempt{}, fmt.Errorf("job and attempt are required: %w", ErrRejected)
	}
	var attempt sqlcgen.Attempt
	err := s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		job, err := q.GetJob(ctx, jobID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		decision := lifecycle.ApplyJob(lifecycle.JobState(job.Status), lifecycle.JobInput{Kind: lifecycle.JobLaunchAuthorized})
		if decision.Class != lifecycle.Valid || decision.Next != string(lifecycle.JobStarting) {
			return fmt.Errorf("launch from %s: %w", job.Status, ErrRejected)
		}
		now := s.Now().UTC().Format(time.RFC3339Nano)
		started := job.StartedAt
		if started == nil {
			started = &now
		}
		rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
			Status: decision.Next, TerminationReason: job.TerminationReason, ExitCode: job.ExitCode,
			StartedAt: started, FinishedAt: job.FinishedAt, ID: job.ID, Revision: job.Revision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		attempt = sqlcgen.Attempt{
			ID: attemptID, JobID: job.ID, EnvironmentID: job.EnvironmentID, ProjectID: job.ProjectID,
			ProcessObserved: 0, CreatedAt: now,
		}
		return q.InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
			ID: attempt.ID, JobID: attempt.JobID, EnvironmentID: attempt.EnvironmentID, ProjectID: attempt.ProjectID,
			ProcessObserved: attempt.ProcessObserved, CreatedAt: attempt.CreatedAt,
		})
	})
	if err != nil {
		return sqlcgen.Attempt{}, err
	}
	return attempt, nil
}

// SetDesired commits an authorized desired state when the revision matches.
// DELETED rejects a later start or stop. The caller has already authorized the request.
func (s *Service) SetDesired(ctx context.Context, environmentID, desired string, revision int64) error {
	decision := desiredChange(desired)
	if decision == "" {
		return fmt.Errorf("desired state %s: %w", desired, ErrRejected)
	}
	return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		rows, err := q.UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
			DesiredState: decision, ID: environmentID, DesiredRevision: revision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			env, err := q.GetEnvironment(ctx, environmentID)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrNotFound
				}
				return err
			}
			if env.DesiredState == "DELETED" {
				return fmt.Errorf("environment is deleted: %w", ErrRejected)
			}
			return journal.ErrStale
		}
		return nil
	})
}

// jobSlotTaken reports the partial unique index that allows one active job
// per environment. A primary-key collision on jobs.id is a different constraint.
func jobSlotTaken(err error) bool {
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	return sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique &&
		strings.Contains(sqliteErr.Error(), "jobs.environment_id")
}

func desiredChange(desired string) string {
	switch desired {
	case "RUNNING", "STOPPED", "DELETED":
		return desired
	default:
		return ""
	}
}

// AllocateGeneration inserts the next runtime generation. A generation is never reused.
func (s *Service) AllocateGeneration(ctx context.Context, environmentID, projectID string) (int64, error) {
	var generation int64
	err := s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		raw, err := q.MaxRuntimeGeneration(ctx, environmentID)
		if err != nil {
			return err
		}
		generation = asInt(raw) + 1
		return q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
			ID: s.NewID(), EnvironmentID: environmentID, ProjectID: projectID,
			Generation: generation, CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
		})
	})
	return generation, err
}

// ReplaceSession inserts the first session or stores a strictly higher epoch.
// An equal or lower epoch is rejected and does not write.
func (s *Service) ReplaceSession(ctx context.Context, runtimeID string, epoch int64) error {
	if epoch < 1 {
		return fmt.Errorf("session epoch %d: %w", epoch, ErrRejected)
	}
	now := s.Now().UTC().Format(time.RFC3339Nano)
	return s.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if _, err := q.GetRuntimeInstance(ctx, runtimeID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		session, err := q.GetSession(ctx, runtimeID)
		if errors.Is(err, sql.ErrNoRows) {
			return q.InsertSession(ctx, sqlcgen.InsertSessionParams{
				RuntimeInstanceID: runtimeID, Epoch: epoch, UpdatedAt: now,
			})
		}
		if err != nil {
			return err
		}
		if session.Epoch >= epoch {
			return fmt.Errorf("session epoch %d is not higher than %d: %w", epoch, session.Epoch, ErrRejected)
		}
		rows, err := q.UpdateSessionEpoch(ctx, sqlcgen.UpdateSessionEpochParams{
			Epoch: epoch, UpdatedAt: now, RuntimeInstanceID: runtimeID,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return nil
	})
}

func (s *Service) begin(ctx context.Context, scopeType, scopeID, key, targetID string, req *apiv1.OperationRequest) (sqlcgen.Operation, bool, error) {
	fp, payload, err := encode(req)
	if err != nil {
		return sqlcgen.Operation{}, false, err
	}
	result, err := journal.Begin(ctx, s.tx(), sqlcgen.InsertOperationParams{
		ID: s.NewID(), ScopeType: scopeType, ScopeID: scopeID, IdempotencyKey: key,
		Fingerprint: fp, Payload: payload, OperationType: req.GetOperationType(),
		TargetID: targetID, CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return sqlcgen.Operation{}, false, err
	}
	return result.Operation, result.Created, nil
}

// ReconcileIncomplete resumes operations left EXECUTING, then UNCERTAIN.
// Inspection decides whether an effect is safe to repeat.
func (s *Service) ReconcileIncomplete(ctx context.Context) error {
	now := func() (string, string) {
		return s.NewID(), s.Now().UTC().Format(time.RFC3339Nano)
	}
	for _, state := range []lifecycle.JournalState{lifecycle.OpExecuting, lifecycle.OpUncertain} {
		state := string(state)
		err := journal.Reconcile(ctx, s.tx(), func(ctx context.Context) ([]sqlcgen.Operation, error) {
			return s.DB.Queries().ListOperationsByState(ctx, state)
		}, s, metadataEffect{s}, now)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) finish(ctx context.Context, op *sqlcgen.Operation, created bool) error {
	if !created && terminalOperation(op.State) {
		return nil
	}
	if op.State == string(lifecycle.OpPending) {
		next, err := s.authorizeAndRun(ctx, *op)
		if err != nil {
			return err
		}
		*op = next
		return nil
	}
	err := journal.Reconcile(ctx, s.tx(), func(ctx context.Context) ([]sqlcgen.Operation, error) {
		fresh, err := s.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: op.ScopeType, ScopeID: op.ScopeID, IdempotencyKey: op.IdempotencyKey,
		})
		if err != nil {
			return nil, err
		}
		if terminalOperation(fresh.State) {
			return nil, nil
		}
		return []sqlcgen.Operation{fresh}, nil
	}, s, metadataEffect{s}, func() (string, string) {
		return s.NewID(), s.Now().UTC().Format(time.RFC3339Nano)
	})
	if err != nil {
		return err
	}
	reloaded, err := s.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: op.ScopeType, ScopeID: op.ScopeID, IdempotencyKey: op.IdempotencyKey,
	})
	if err != nil {
		return err
	}
	*op = reloaded
	return nil
}

func terminalOperation(state string) bool {
	switch lifecycle.JournalState(state) {
	case lifecycle.OpSucceeded, lifecycle.OpFailed, lifecycle.OpAborted:
		return true
	default:
		return false
	}
}

func (s *Service) authorizeAndRun(ctx context.Context, op sqlcgen.Operation) (sqlcgen.Operation, error) {
	now := s.Now().UTC().Format(time.RFC3339Nano)
	op, err := journal.Authorize(ctx, s.tx(), op, s.NewID(), now)
	if err != nil {
		return sqlcgen.Operation{}, err
	}
	next, err := journal.Run(ctx, s.tx(), op, metadataEffect{s}, 1, now)
	if errors.Is(err, ErrAlreadyExists) {
		if _, observeErr := journal.Observe(ctx, s.tx(), op, lifecycle.OpDefinitiveFail, 1, now, "name conflict"); observeErr != nil {
			return sqlcgen.Operation{}, observeErr
		}
		return sqlcgen.Operation{}, ErrAlreadyExists
	}
	return next, err
}

func nameTaken(err error) bool {
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	return sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique &&
		strings.Contains(sqliteErr.Error(), "environments")
}

type metadataEffect struct{ s *Service }

func (e metadataEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	var req apiv1.OperationRequest
	if err := proto.Unmarshal(op.Payload, &req); err != nil {
		return err
	}
	now := e.s.Now().UTC().Format(time.RFC3339Nano)
	switch op.OperationType {
	case opCreateWorkspace:
		return e.s.DB.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: op.TargetID, Name: req.GetName(), CreatedAt: now})
	case opCreateProject:
		err := e.s.DB.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: op.TargetID, WorkspaceID: req.GetWorkspaceId(), Name: req.GetName(), CreatedAt: now})
		if err != nil {
			if _, getErr := e.s.DB.Queries().GetProject(ctx, op.TargetID); getErr != nil {
				return err
			}
		}
		return e.s.assignIdentity(ctx, op.TargetID)
	case opCreateEnvironment:
		err := e.s.DB.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
			ID: op.TargetID, ProjectID: req.GetProjectId(), WorkspaceID: req.GetWorkspaceId(), Name: req.GetName(),
			DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: now,
		})
		if nameTaken(err) {
			return fmt.Errorf("environment name %s: %w", req.GetName(), ErrAlreadyExists)
		}
		return err
	default:
		return fmt.Errorf("unknown operation %s", op.OperationType)
	}
}

// Inspect reports whether a metadata create is present. Launch is never safe to repeat.
func (s *Service) Inspect(ctx context.Context, op sqlcgen.Operation) (journal.Inspection, error) {
	if op.OperationType == "LAUNCH" {
		return journal.Inspection{}, nil
	}
	var err error
	switch op.OperationType {
	case opCreateWorkspace:
		_, err = s.DB.Queries().GetWorkspace(ctx, op.TargetID)
	case opCreateProject:
		row, getErr := s.DB.Queries().GetProject(ctx, op.TargetID)
		if getErr != nil {
			err = getErr
			break
		}
		if s.Identities != nil && s.Identities.Remap && row.ProjectUid == nil {
			return journal.Inspection{SafeToRepeat: true}, nil
		}
		return journal.Inspection{EffectDone: true}, nil
	case opCreateEnvironment:
		_, err = s.DB.Queries().GetEnvironment(ctx, op.TargetID)
	default:
		return journal.Inspection{Unavailable: true}, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return journal.Inspection{SafeToRepeat: true}, nil
	}
	if err != nil {
		return journal.Inspection{Unavailable: true}, nil
	}
	return journal.Inspection{EffectDone: true}, nil
}

func encode(req *apiv1.OperationRequest) ([]byte, []byte, error) {
	fp, err := journal.Fingerprint(req)
	if err != nil {
		return nil, nil, err
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		return nil, nil, err
	}
	return fp, payload, nil
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Service) assignIdentity(ctx context.Context, projectID string) error {
	if s.Identities == nil || !s.Identities.Remap {
		return nil
	}
	if s.Identities.Count == 0 {
		return fmt.Errorf("project identity count is required: %w", ErrRejected)
	}
	return s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		row, err := q.GetProjectIdentity(ctx, projectID)
		if err != nil {
			return err
		}
		if row.ProjectUid != nil {
			return nil
		}
		raw, err := q.MaxProjectUID(ctx)
		if err != nil {
			return err
		}
		next := int64(s.Identities.UIDBase)
		if max := asInt(raw); max+1 > next {
			next = max + 1
		}
		limit := int64(s.Identities.UIDBase) + int64(s.Identities.Count)
		if next < int64(s.Identities.UIDBase) || next >= limit {
			return fmt.Errorf("project identity exhausted: %w", ErrRejected)
		}
		gid := int64(s.Identities.GIDBase) + (next - int64(s.Identities.UIDBase))
		rows, err := q.SetProjectIdentity(ctx, sqlcgen.SetProjectIdentityParams{ProjectUid: &next, ProjectGid: &gid, ID: projectID})
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrRejected
		}
		return nil
	})
}

func asInt(raw any) int64 {
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	default:
		return 0
	}
}

func newID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}
