// Package journal records operation intent, authorizes execution, and reconciles
// ambiguous outcomes. It does not call Docker or any other external system.
package journal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

// ErrConflict is returned when an idempotency key is reused with a different request.
var ErrConflict = errors.New("idempotency key reused with a different request")

// ErrStale is returned when a conditional update matches no row.
var ErrStale = errors.New("stale revision")

// ErrCrashed is returned when a failpoint stops the sequence before the next commit.
var ErrCrashed = errors.New("failpoint")

// ErrFenced is returned when a new writer is blocked by a runtime that is still attached.
var ErrFenced = errors.New("writer still attached")

// ErrNotFound is returned when a container id is absent.
var ErrNotFound = errors.New("container not found")

// Effect performs one external effect. A metadata insert counts as an effect.
type Effect interface {
	Do(ctx context.Context, op sqlcgen.Operation) error
}

// Inspection is what an inspector learned about one operation.
type Inspection struct {
	// EffectDone is true when the intended effect is present.
	EffectDone bool
	// DefinitiveFailure is true when the effect will not happen and partial effects are accounted for.
	DefinitiveFailure bool
	// Unavailable is true when the inspector cannot see the outcome.
	Unavailable bool
	// SafeToRepeat is true only for a create whose object is absent, or a delete whose object is still present.
	// Job launch must leave this false.
	SafeToRepeat bool
	// NoEffectPrevented is true when nothing happened and further execution is prevented.
	NoEffectPrevented bool
}

// Inspector reads the real outcome of an operation.
type Inspector interface {
	Inspect(ctx context.Context, op sqlcgen.Operation) (Inspection, error)
}

// Queries is the store surface the journal uses inside one transaction.
type Queries interface {
	GetOperationByKey(ctx context.Context, arg sqlcgen.GetOperationByKeyParams) (sqlcgen.Operation, error)
	InsertOperation(ctx context.Context, arg sqlcgen.InsertOperationParams) error
	UpdateOperationState(ctx context.Context, arg sqlcgen.UpdateOperationStateParams) (int64, error)
	InsertOperationAttempt(ctx context.Context, arg sqlcgen.InsertOperationAttemptParams) error
	FinishOperationAttempt(ctx context.Context, arg sqlcgen.FinishOperationAttemptParams) error
	NextOperationAttemptNumber(ctx context.Context, operationID string) (int64, error)
	GetOpenOperationAttempt(ctx context.Context, operationID string) (sqlcgen.OperationAttempt, error)
	ListOperationsByState(ctx context.Context, state string) ([]sqlcgen.Operation, error)
	GetAttempt(ctx context.Context, id string) (sqlcgen.Attempt, error)
	GetJob(ctx context.Context, id string) (sqlcgen.Job, error)
	UpdateJobStatus(ctx context.Context, arg sqlcgen.UpdateJobStatusParams) (int64, error)
	InsertRecoveryFinding(ctx context.Context, arg sqlcgen.InsertRecoveryFindingParams) error
	ListRecoveryFindingsByAttempt(ctx context.Context, attemptID string) ([]sqlcgen.RecoveryFinding, error)
}

// Tx runs fn in one database transaction.
type Tx func(ctx context.Context, fn func(Queries) error) error

// Fingerprint is SHA-256 over the deterministic protobuf encoding.
func Fingerprint(req *apiv1.OperationRequest) ([]byte, error) {
	body, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	return sum[:], nil
}

// Begin records a new operation or returns the existing one for the key.
type BeginResult struct {
	Operation sqlcgen.Operation
	Created   bool
}

// Begin inserts intent or returns the stored operation. Authorization is checked by the caller
// before it uses an existing operation.
func Begin(ctx context.Context, tx Tx, arg sqlcgen.InsertOperationParams) (BeginResult, error) {
	arg.State = string(lifecycle.OpPending)
	arg.Revision = 1
	var result BeginResult
	err := tx(ctx, func(q Queries) error {
		existing, err := q.GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
			ScopeType: arg.ScopeType, ScopeID: arg.ScopeID, IdempotencyKey: arg.IdempotencyKey,
		})
		if err == nil {
			if !bytesEqual(existing.Fingerprint, arg.Fingerprint) {
				return ErrConflict
			}
			result.Operation = existing
			return nil
		}
		if !isNoRows(err) {
			return err
		}
		if err := q.InsertOperation(ctx, arg); err != nil {
			return err
		}
		result.Created = true
		result.Operation = sqlcgen.Operation{
			ID: arg.ID, ScopeType: arg.ScopeType, ScopeID: arg.ScopeID, IdempotencyKey: arg.IdempotencyKey,
			Fingerprint: arg.Fingerprint, Payload: arg.Payload, State: arg.State, OperationType: arg.OperationType,
			TargetID: arg.TargetID, Revision: 1, CreatedAt: arg.CreatedAt,
		}
		return nil
	})
	if err != nil {
		return BeginResult{}, err
	}
	if err := hit("after_intent_commit"); err != nil && result.Created {
		return result, err
	}
	return result, nil
}

// Authorize commits EXECUTING and records an attempt before the caller performs the effect.
func Authorize(ctx context.Context, tx Tx, op sqlcgen.Operation, attemptID, startedAt string) (sqlcgen.Operation, error) {
	decision := lifecycle.ApplyJournal(lifecycle.JournalState(op.State), lifecycle.OpAuthorize)
	if decision.Class != lifecycle.Valid {
		return op, fmt.Errorf("authorize from %s: %w", op.State, ErrStale)
	}
	var next sqlcgen.Operation
	err := tx(ctx, func(q Queries) error {
		rows, err := q.UpdateOperationState(ctx, sqlcgen.UpdateOperationStateParams{
			State: decision.Next, ID: op.ID, Revision: op.Revision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrStale
		}
		n, err := q.NextOperationAttemptNumber(ctx, op.ID)
		if err != nil {
			return err
		}
		if err := q.InsertOperationAttempt(ctx, sqlcgen.InsertOperationAttemptParams{
			ID: attemptID, OperationID: op.ID, AttemptNumber: n, StartedAt: startedAt,
		}); err != nil {
			return err
		}
		next = op
		next.State = decision.Next
		next.Revision = op.Revision + 1
		return nil
	})
	if err != nil {
		return sqlcgen.Operation{}, err
	}
	if err := hit("after_executing_commit"); err != nil {
		return next, err
	}
	return next, nil
}

// Run performs the effect and records the observation. It refuses to run unless the
// operation is EXECUTING.
func Run(ctx context.Context, tx Tx, op sqlcgen.Operation, effect Effect, attemptNumber int64, finishedAt string) (sqlcgen.Operation, error) {
	if op.State != string(lifecycle.OpExecuting) {
		return op, fmt.Errorf("run from %s", op.State)
	}
	if err := effect.Do(ctx, op); err != nil {
		return op, err
	}
	if err := hit("after_effect_before_observe"); err != nil {
		return op, err
	}
	return Observe(ctx, tx, op, lifecycle.OpVerified, attemptNumber, finishedAt, "succeeded")
}

// Observe applies one journal event and finishes the attempt row when attemptNumber is positive.
func Observe(ctx context.Context, tx Tx, op sqlcgen.Operation, kind lifecycle.JournalEventKind, attemptNumber int64, finishedAt, outcome string) (sqlcgen.Operation, error) {
	decision := lifecycle.ApplyJournal(lifecycle.JournalState(op.State), kind)
	if decision.Class != lifecycle.Valid {
		return op, fmt.Errorf("observe %s from %s", kind, op.State)
	}
	var next sqlcgen.Operation
	err := tx(ctx, func(q Queries) error {
		rows, err := q.UpdateOperationState(ctx, sqlcgen.UpdateOperationStateParams{
			State: decision.Next, ID: op.ID, Revision: op.Revision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrStale
		}
		if attemptNumber > 0 {
			if err := q.FinishOperationAttempt(ctx, sqlcgen.FinishOperationAttemptParams{
				FinishedAt: &finishedAt, Outcome: &outcome, OperationID: op.ID, AttemptNumber: attemptNumber,
			}); err != nil {
				return err
			}
		}
		next = op
		next.State = decision.Next
		next.Revision = op.Revision + 1
		return nil
	})
	if err != nil {
		return sqlcgen.Operation{}, err
	}
	if err := hit("after_observe_commit"); err != nil {
		return next, err
	}
	return next, nil
}

// Reconcile inspects EXECUTING and UNCERTAIN operations. A launch is never retried.
// Create is retried only when the inspector says the object is absent. Delete is retried
// only when the inspector says the object is still present.
func Reconcile(ctx context.Context, tx Tx, load func(context.Context) ([]sqlcgen.Operation, error), inspector Inspector, effect Effect, now func() (id, at string)) error {
	ops, err := load(ctx)
	if err != nil {
		return err
	}
	for _, op := range ops {
		seen, err := inspector.Inspect(ctx, op)
		if err != nil {
			return err
		}
		if seen.Unavailable {
			continue
		}
		var kind lifecycle.JournalEventKind
		switch {
		case seen.EffectDone:
			if op.State == string(lifecycle.OpExecuting) {
				kind = lifecycle.OpVerified
			} else {
				kind = lifecycle.OpDiscovered
			}
		case seen.NoEffectPrevented:
			kind = lifecycle.OpNoEffectPrevented
		case seen.DefinitiveFailure:
			kind = lifecycle.OpDefinitiveFail
		case seen.SafeToRepeat && op.OperationType != "LAUNCH":
			if op.State == string(lifecycle.OpExecuting) {
				moved, err := observeOpen(ctx, tx, op, lifecycle.OpAmbiguous, now)
				if err != nil {
					return err
				}
				op = moved
			}
			kind = lifecycle.OpSafeRetry
		default:
			if op.State == string(lifecycle.OpExecuting) {
				moved, err := observeOpen(ctx, tx, op, lifecycle.OpAmbiguous, now)
				if err != nil {
					return err
				}
				op = moved
			}
			continue
		}
		if kind == lifecycle.OpSafeRetry {
			moved, err := observeOpen(ctx, tx, op, kind, now)
			if err != nil {
				return err
			}
			id, at := now()
			number, err := startAttempt(ctx, tx, moved.ID, id, at)
			if err != nil {
				return err
			}
			if _, err := Run(ctx, tx, moved, effect, number, at); err != nil {
				return err
			}
			continue
		}
		if _, err := observeOpen(ctx, tx, op, kind, now); err != nil {
			return err
		}
	}
	return nil
}

func kindOutcome(kind lifecycle.JournalEventKind) string {
	return string(kind)
}

// observeOpen finishes the unfinished attempt, when one exists, and applies kind.
func observeOpen(ctx context.Context, tx Tx, op sqlcgen.Operation, kind lifecycle.JournalEventKind, now func() (string, string)) (sqlcgen.Operation, error) {
	attemptNumber, err := openAttemptNumber(ctx, tx, op.ID)
	if err != nil {
		return sqlcgen.Operation{}, err
	}
	return Observe(ctx, tx, op, kind, attemptNumber, nowTime(now), kindOutcome(kind))
}

// openAttemptNumber returns the unfinished attempt, or 0 when none is open.
func openAttemptNumber(ctx context.Context, tx Tx, operationID string) (int64, error) {
	var number int64
	err := tx(ctx, func(q Queries) error {
		attempt, err := q.GetOpenOperationAttempt(ctx, operationID)
		if err != nil {
			return err
		}
		number = attempt.AttemptNumber
		return nil
	})
	if isNoRows(err) {
		return 0, nil
	}
	return number, err
}

func nowTime(now func() (string, string)) string {
	_, at := now()
	return at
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

func startAttempt(ctx context.Context, tx Tx, operationID, attemptID, startedAt string) (int64, error) {
	var number int64
	err := tx(ctx, func(q Queries) error {
		n, err := q.NextOperationAttemptNumber(ctx, operationID)
		if err != nil {
			return err
		}
		number = n
		return q.InsertOperationAttempt(ctx, sqlcgen.InsertOperationAttemptParams{
			ID: attemptID, OperationID: operationID, AttemptNumber: n, StartedAt: startedAt,
		})
	})
	return number, err
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
