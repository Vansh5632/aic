package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

const reasonMissing = "container is missing, recreate the environment"
const reasonResolver = "container DNS does not match the approved resolver, run aic env recreate"

// errStartHeld means start recorded why the container was not started.
var errStartHeld = errors.New("start held")

// settleEnded handles a runtime that is verified not running (ADR-0011, "A
// runtime that ends without a stop request"). The job is resolved first, so no
// later start can repeat an attempt. It reports true when the pass is finished.
func (l *Loop) settleEnded(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, job sqlcgen.Job, hasJob bool) (bool, error) {
	if runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return false, nil
	}
	observed := lifecycle.EnvState(env.ObservedState)
	switch observed {
	case lifecycle.EnvRunning, lifecycle.EnvUnknown, lifecycle.EnvError:
	case lifecycle.EnvStarting, lifecycle.EnvStopping, lifecycle.EnvStopped:
		if !hasJob && observed != lifecycle.EnvStarting {
			return false, nil
		}
	default:
		return false, nil
	}
	seen, err := l.Runtime.Inspect(ctx, *runtime.ContainerID)
	missing := errors.Is(err, ErrNotFound)
	if err != nil && !missing {
		return true, l.markUnknown(ctx, env)
	}
	if seen.Running {
		return false, nil
	}
	if hasJob {
		if resolved, err := l.resolveEnded(ctx, job); err != nil || resolved {
			// The next pass reads the terminal job and continues.
			return true, err
		}
	}
	switch observed {
	case lifecycle.EnvStopping, lifecycle.EnvStopped:
		return false, nil
	case lifecycle.EnvStarting:
		if !missing {
			// start decides whether the recorded start already took effect.
			return false, nil
		}
	}
	return true, l.recordEnded(ctx, env, runtime, endedReason(seen, missing))
}

// resolveEnded resolves the job of a runtime that is not running. An attempt row
// means that the launch may have been sent. It reports whether the job changed.
func (l *Loop) resolveEnded(ctx context.Context, job sqlcgen.Job) (bool, error) {
	attempt, err := l.DB.Queries().GetAttemptByJob(ctx, job.ID)
	if errors.Is(err, sql.ErrNoRows) {
		switch lifecycle.JobState(job.Status) {
		case lifecycle.JobCanceling:
			return true, l.applyJob(ctx, job, lifecycle.JobCancelPrevention, nil)
		case lifecycle.JobStarting:
			return true, l.applyJob(ctx, job, lifecycle.JobLaunchFailed, nil)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, l.commitEndedLost(ctx, job, attempt)
}

// commitEndedLost records what each recovery source shows once the launcher
// process is gone, and commits LOST in the same transaction. The launcher keeps
// attempts only in memory (ADR-0010) and the V1 sidecar keeps no journal.
func (l *Loop) commitEndedLost(ctx context.Context, job sqlcgen.Job, attempt sqlcgen.Attempt) error {
	at := l.Now().UTC().Format(time.RFC3339Nano)
	return l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		for _, item := range []struct{ source, finding string }{
			{SourceOperationJournal, FindingDelayedExecutionPrevented},
			{SourceRuntimeInspection, FindingAbsentOrRetired},
			{SourceLauncherRecords, FindingObserved},
			{SourceSupervisorRecords, FindingObserved},
			{SourceExitEvidence, FindingNoTrustworthyOutcome},
			{SourceGenerationAttempt, FindingObserved},
		} {
			if err := insertFinding(ctx, q, sqlcgen.InsertRecoveryFindingParams{
				ID: l.NewID(), JobID: job.ID, AttemptID: attempt.ID,
				Source: item.source, Finding: item.finding, Exhausted: 1, CreatedAt: at,
			}); err != nil {
				return err
			}
		}
		same := func(_ context.Context, fn func(Queries) error) error { return fn(q) }
		decision, err := CommitLost(ctx, same, job.ID, attempt.ID, at)
		if err != nil {
			return err
		}
		if decision.Next != string(lifecycle.JobLost) {
			return fmt.Errorf("job %s was not resolved after its runtime ended", job.ID)
		}
		return nil
	})
}

// releaseEnded retires what pointed at a container that is verified not running.
// It reports false while a route is still draining.
func (l *Loop) releaseEnded(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) (bool, error) {
	if l.Exposures != nil {
		done, err := l.Exposures.RetireEnvironment(ctx, env.ID, runtime.Generation, "EMERGENCY", l.Now())
		if err != nil || !done {
			return false, err
		}
	}
	return true, l.releaseEndpoint(ctx, env, runtime)
}

// recordEnded releases what pointed at the dead container and records STOPPED.
// The sidecar keeps running, as it does after an ADR-0014 container stop. The
// container is dead whether or not the firewall can be changed, so a failed
// release is still recorded as STOPPED. start repeats the release and refuses to
// continue without it.
func (l *Loop) recordEnded(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, reason string) error {
	released, releaseErr := l.releaseEnded(ctx, env, runtime)
	if errors.Is(releaseErr, ErrCrashed) || (releaseErr == nil && !released) {
		return releaseErr
	}
	if err := l.noteEnded(ctx, env, runtime, reason); err != nil {
		return errors.Join(releaseErr, err)
	}
	observed := lifecycle.EnvState(env.ObservedState)
	if observed == lifecycle.EnvRunning || observed == lifecycle.EnvStarting {
		if err := l.applyEnv(ctx, env.ID, lifecycle.EnvDefinitiveFailure); err != nil {
			return errors.Join(releaseErr, err)
		}
		observed = lifecycle.EnvError
	}
	return errors.Join(releaseErr, l.forceObserved(ctx, env.ID, observed, lifecycle.EnvStopped))
}

// noteEnded stores the reason that status reports.
func (l *Loop) noteEnded(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, reason string) error {
	return l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		row, err := q.GetEnvironmentStart(ctx, env.ID)
		if err == nil && row.EndedReason == reason {
			return nil
		}
		if errors.Is(err, sql.ErrNoRows) {
			// An empty boot identity never matches, so this row does not count
			// as a start.
			err = q.PutEnvironmentStart(ctx, sqlcgen.PutEnvironmentStartParams{
				EnvironmentID: env.ID, DesiredRevision: env.DesiredRevision, Generation: runtime.Generation,
				CreatedAt: l.Now().UTC().Format(time.RFC3339Nano),
			})
		}
		if err != nil {
			return err
		}
		return q.SetEnvironmentEndedReason(ctx, sqlcgen.SetEnvironmentEndedReasonParams{EndedReason: reason, EnvironmentID: env.ID})
	})
}

func endedReason(seen Container, missing bool) string {
	switch {
	case missing:
		return reasonMissing
	case seen.OOMKilled:
		return fmt.Sprintf("container exited with code %d after a memory limit kill", seen.ExitCode)
	default:
		return fmt.Sprintf("container exited with code %d", seen.ExitCode)
	}
}

// startAllowed applies the ADR-0011 start rule to a container that is not running.
func (l *Loop) startAllowed(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, seen Container) (bool, error) {
	last, err := l.DB.Queries().GetEnvironmentStart(ctx, env.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return lifecycle.StartAllowed(
		lifecycle.StartKey{BootID: l.BootID, Revision: env.DesiredRevision, Generation: runtime.Generation},
		lifecycle.StartKey{BootID: last.BootID, Revision: last.DesiredRevision, Generation: last.Generation},
		true, seen.StartedAt != last.PriorStartedAt,
	), nil
}

// recordStart commits the start before Docker performs it. The new launcher
// process has a new instance id, so the previous one is cleared.
func (l *Loop) recordStart(ctx context.Context, env sqlcgen.Environment, runtime *sqlcgen.RuntimeInstance, seen Container) error {
	err := l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		if err := q.PutEnvironmentStart(ctx, sqlcgen.PutEnvironmentStartParams{
			EnvironmentID: env.ID, BootID: l.BootID, DesiredRevision: env.DesiredRevision,
			Generation: runtime.Generation, PriorStartedAt: seen.StartedAt,
			CreatedAt: l.Now().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			return err
		}
		return q.SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: runtime.ContainerID, ID: runtime.ID})
	})
	if err != nil {
		return err
	}
	runtime.LauncherInstanceID = nil
	return hit("after_start_intent")
}

// releaseEndpoint retires the network identity of a container that is verified
// not running. Its veth is gone, and the next start gets a new one.
func (l *Loop) releaseEndpoint(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.Attachments == nil {
		return nil
	}
	row, err := l.DB.Queries().GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{
		EnvironmentID: env.ID, Generation: runtime.Generation,
	})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && row.VethIndex == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	return l.retireAttachment(ctx, env, runtime)
}
