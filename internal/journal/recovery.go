package journal

import (
	"context"
	"errors"
	"fmt"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// Recovery sources are the drawers ADR-0011 requires before LOST.
const (
	SourceOperationJournal  = "operation journal"
	SourceRuntimeInspection = "runtime inspection"
	SourceLauncherRecords   = "launcher execution records"
	SourceSupervisorRecords = "supervisor execution records"
	SourceExitEvidence      = "persisted exit and termination evidence"
	SourceGenerationAttempt = "runtime generation and attempt identity"
)

// Finding tokens CommitLost reads from an exhausted row.
// FindingObserved exhausts a drawer without establishing one of the other three LOST conditions.
const (
	FindingAbsentOrRetired           = "absent_or_retired"
	FindingDelayedExecutionPrevented = "delayed_execution_prevented"
	FindingNoTrustworthyOutcome      = "no_trustworthy_outcome"
	FindingObserved                  = "observed"
)

// ErrNotConflicting is returned when a report is not a conflicting identity.
var ErrNotConflicting = errors.New("report is not conflicting")

// ErrAttemptMissing is returned when the stored attempt row does not exist.
var ErrAttemptMissing = errors.New("attempt is not stored")

var recoverySources = []string{
	SourceOperationJournal,
	SourceRuntimeInspection,
	SourceLauncherRecords,
	SourceSupervisorRecords,
	SourceExitEvidence,
	SourceGenerationAttempt,
}

// RecordFinding writes one recovery note for an attempt the notebook already stores.
func RecordFinding(ctx context.Context, tx Tx, arg sqlcgen.InsertRecoveryFindingParams) error {
	if err := validateFinding(arg); err != nil {
		return err
	}
	return tx(ctx, func(q Queries) error {
		return insertFinding(ctx, q, arg)
	})
}

// NoteConflict preserves the job and records an open finding for a conflicting report.
// A report that names an attempt the notebook has not stored writes nothing.
func NoteConflict(ctx context.Context, tx Tx, current, report lifecycle.Identity, findingID, at string) error {
	if lifecycle.ClassifyIdentity(current, report) != lifecycle.Conflicting {
		return ErrNotConflicting
	}
	return tx(ctx, func(q Queries) error {
		attempt, err := q.GetAttempt(ctx, current.AttemptID)
		if isNoRows(err) {
			return ErrAttemptMissing
		}
		if err != nil {
			return err
		}
		if attempt.JobID != current.JobID || attempt.EnvironmentID != current.EnvironmentID {
			return ErrAttemptMissing
		}
		return insertFinding(ctx, q, sqlcgen.InsertRecoveryFindingParams{
			ID:        findingID,
			JobID:     attempt.JobID,
			AttemptID: attempt.ID,
			Source:    SourceGenerationAttempt,
			Finding:   conflictFinding(current, report),
			Exhausted: 0,
			CreatedAt: at,
		})
	})
}

// CommitLost moves the job to LOST only when the stored findings satisfy ADR-0011.
// A terminal job is left unchanged. An incomplete search leaves the status unchanged.
func CommitLost(ctx context.Context, tx Tx, jobID, attemptID, finishedAt string) (lifecycle.Decision, error) {
	var decision lifecycle.Decision
	err := tx(ctx, func(q Queries) error {
		job, err := q.GetJob(ctx, jobID)
		if err != nil {
			return err
		}
		findings, err := q.ListRecoveryFindingsByAttempt(ctx, attemptID)
		if err != nil {
			return err
		}
		decision = lifecycle.ApplyJob(lifecycle.JobState(job.Status), lifecycle.JobInput{
			Kind: lifecycle.JobLostConditions,
			Lost: evidenceFrom(findings, jobID),
		})
		if decision.Class != lifecycle.Valid || decision.Next != string(lifecycle.JobLost) {
			return nil
		}
		rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
			Status:            decision.Next,
			TerminationReason: job.TerminationReason,
			ExitCode:          job.ExitCode,
			StartedAt:         job.StartedAt,
			FinishedAt:        &finishedAt,
			ID:                job.ID,
			Revision:          job.Revision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrStale
		}
		return nil
	})
	if err != nil {
		return lifecycle.Decision{}, err
	}
	return decision, nil
}

func validateFinding(arg sqlcgen.InsertRecoveryFindingParams) error {
	if arg.Exhausted != 0 && arg.Exhausted != 1 {
		return fmt.Errorf("exhausted %d", arg.Exhausted)
	}
	if !knownSource(arg.Source) {
		return fmt.Errorf("unknown recovery source %s", arg.Source)
	}
	return nil
}

func insertFinding(ctx context.Context, q Queries, arg sqlcgen.InsertRecoveryFindingParams) error {
	attempt, err := q.GetAttempt(ctx, arg.AttemptID)
	if isNoRows(err) {
		return ErrAttemptMissing
	}
	if err != nil {
		return err
	}
	if attempt.JobID != arg.JobID {
		return ErrAttemptMissing
	}
	return q.InsertRecoveryFinding(ctx, arg)
}

func knownSource(source string) bool {
	for _, candidate := range recoverySources {
		if candidate == source {
			return true
		}
	}
	return false
}

func evidenceFrom(rows []sqlcgen.RecoveryFinding, jobID string) lifecycle.LostEvidence {
	exhausted := map[string]bool{}
	var evidence lifecycle.LostEvidence
	for _, row := range rows {
		if row.JobID != jobID || row.Exhausted != 1 {
			continue
		}
		exhausted[row.Source] = true
		switch row.Finding {
		case FindingAbsentOrRetired:
			evidence.AbsentOrRetired = true
		case FindingDelayedExecutionPrevented:
			evidence.DelayedExecutionPrevented = true
		case FindingNoTrustworthyOutcome:
			evidence.NoTrustworthyOutcome = true
		}
	}
	evidence.SourcesExhausted = true
	for _, source := range recoverySources {
		if !exhausted[source] {
			evidence.SourcesExhausted = false
			break
		}
	}
	return evidence
}

func conflictFinding(current, report lifecycle.Identity) string {
	switch {
	case report.EnvironmentID != current.EnvironmentID:
		return "environment " + report.EnvironmentID
	case report.JobID != current.JobID:
		return "job " + report.JobID
	case report.Generation > current.Generation:
		return fmt.Sprintf("generation %d", report.Generation)
	case report.AttemptID != current.AttemptID:
		return "attempt " + report.AttemptID
	default:
		return fmt.Sprintf("epoch %d", report.Epoch)
	}
}
