// Package lifecycle is the pure environment, job, and journal transition
// rules from ADR-0011. It imports nothing from this repository.
package lifecycle

// Class is how a state and event pair was classified.
type Class int

const (
	Valid Class = iota
	Duplicate
	Stale
	Conflicting
	Ambiguous
	Unlisted
	TerminalPreserved
	Recorded
)

// JobState is a job lifecycle state.
type JobState string

const (
	JobPending   JobState = "PENDING"
	JobStarting  JobState = "STARTING"
	JobRunning   JobState = "RUNNING"
	JobCanceling JobState = "CANCELING"
	JobSucceeded JobState = "SUCCEEDED"
	JobFailed    JobState = "FAILED"
	JobCanceled  JobState = "CANCELED"
	JobTimedOut  JobState = "TIMED_OUT"
	JobLost      JobState = "LOST"
)

// JobEventKind is one job event.
type JobEventKind string

const (
	JobLaunchAuthorized   JobEventKind = "launch_authorized"
	JobPreparationFailed  JobEventKind = "preparation_failed"
	JobCancelVerified     JobEventKind = "cancel_verified"
	JobTimeoutVerified    JobEventKind = "timeout_verified"
	JobCancelRequested    JobEventKind = "cancel_requested"
	JobPreparationTimeout JobEventKind = "preparation_timeout"
	JobExecutionConfirmed JobEventKind = "execution_confirmed"
	JobLaunchFailed       JobEventKind = "launch_failed"
	JobLaunchTimeout      JobEventKind = "launch_timeout"
	JobNaturalSuccess     JobEventKind = "natural_success"
	JobNaturalFailure     JobEventKind = "natural_failure"
	JobExecutionTimeout   JobEventKind = "execution_timeout"
	JobCancelTermination  JobEventKind = "cancel_termination"
	JobCancelPrevention   JobEventKind = "cancel_prevention"
	JobTimeoutTermination JobEventKind = "timeout_termination"
	JobTimeoutPrevention  JobEventKind = "timeout_prevention"
	JobLostConditions     JobEventKind = "lost_conditions"
	JobProcessStarted     JobEventKind = "process_started"
	JobAmbiguousLaunch    JobEventKind = "ambiguous_launch"
)

// JobStates is every job state, in a stable order.
func JobStates() []JobState {
	return []JobState{
		JobPending, JobStarting, JobRunning, JobCanceling,
		JobSucceeded, JobFailed, JobCanceled, JobTimedOut, JobLost,
	}
}

// JobEvents is every job event, in a stable order.
func JobEvents() []JobEventKind {
	return []JobEventKind{
		JobLaunchAuthorized, JobPreparationFailed, JobCancelVerified, JobTimeoutVerified,
		JobCancelRequested, JobPreparationTimeout, JobExecutionConfirmed, JobLaunchFailed,
		JobLaunchTimeout, JobNaturalSuccess, JobNaturalFailure, JobExecutionTimeout,
		JobCancelTermination, JobCancelPrevention, JobTimeoutTermination, JobTimeoutPrevention,
		JobLostConditions, JobProcessStarted, JobAmbiguousLaunch,
	}
}

// LostEvidence is the four conditions that must all hold before LOST.
type LostEvidence struct {
	AbsentOrRetired           bool
	DelayedExecutionPrevented bool
	NoTrustworthyOutcome      bool
	SourcesExhausted          bool
}

// Complete reports whether every LOST condition holds.
func (e LostEvidence) Complete() bool {
	return e.AbsentOrRetired && e.DelayedExecutionPrevented && e.NoTrustworthyOutcome && e.SourcesExhausted
}

// JobInput is one job event plus the evidence it carries.
type JobInput struct {
	Kind JobEventKind
	Lost LostEvidence
}

// Decision is the result of one transition.
type Decision struct {
	Class Class
	Next  string
}

func terminalJob(state JobState) bool {
	switch state {
	case JobSucceeded, JobFailed, JobCanceled, JobTimedOut, JobLost:
		return true
	default:
		return false
	}
}

// ApplyJob returns the next job state. An unlisted pair does not change state.
func ApplyJob(state JobState, in JobInput) Decision {
	if terminalJob(state) {
		return Decision{Class: TerminalPreserved, Next: string(state)}
	}
	next, class, ok := jobRule(state, in)
	if !ok {
		return Decision{Class: Unlisted, Next: string(state)}
	}
	return Decision{Class: class, Next: string(next)}
}

func jobRule(state JobState, in JobInput) (JobState, Class, bool) {
	switch state {
	case JobPending:
		switch in.Kind {
		case JobLaunchAuthorized:
			return JobStarting, Valid, true
		case JobPreparationFailed:
			return JobFailed, Valid, true
		case JobCancelVerified:
			return JobCanceled, Valid, true
		case JobTimeoutVerified:
			return JobTimedOut, Valid, true
		case JobCancelRequested, JobPreparationTimeout:
			return JobCanceling, Valid, true
		default:
			return "", 0, false
		}
	case JobStarting:
		switch in.Kind {
		case JobExecutionConfirmed:
			return JobRunning, Valid, true
		case JobLaunchFailed:
			return JobFailed, Valid, true
		case JobCancelRequested, JobLaunchTimeout:
			return JobCanceling, Valid, true
		case JobNaturalSuccess:
			return JobSucceeded, Valid, true
		case JobNaturalFailure:
			return JobFailed, Valid, true
		case JobAmbiguousLaunch:
			return JobStarting, Ambiguous, true
		case JobLostConditions:
			if !in.Lost.Complete() {
				return "", 0, false
			}
			return JobLost, Valid, true
		default:
			return "", 0, false
		}
	case JobRunning:
		switch in.Kind {
		case JobNaturalSuccess:
			return JobSucceeded, Valid, true
		case JobNaturalFailure:
			return JobFailed, Valid, true
		case JobCancelRequested, JobExecutionTimeout:
			return JobCanceling, Valid, true
		case JobAmbiguousLaunch:
			return JobRunning, Ambiguous, true
		case JobLostConditions:
			if !in.Lost.Complete() {
				return "", 0, false
			}
			return JobLost, Valid, true
		default:
			return "", 0, false
		}
	case JobCanceling:
		switch in.Kind {
		case JobNaturalSuccess:
			return JobSucceeded, Valid, true
		case JobNaturalFailure, JobLaunchFailed:
			return JobFailed, Valid, true
		case JobProcessStarted:
			return JobCanceling, Recorded, true
		case JobCancelTermination, JobCancelPrevention:
			return JobCanceled, Valid, true
		case JobTimeoutTermination, JobTimeoutPrevention:
			return JobTimedOut, Valid, true
		case JobLostConditions:
			if !in.Lost.Complete() {
				return "", 0, false
			}
			return JobLost, Valid, true
		default:
			return "", 0, false
		}
	default:
		return "", 0, false
	}
}

// EnvState is an observed environment state.
type EnvState string

const (
	EnvAbsent   EnvState = "ABSENT"
	EnvCreating EnvState = "CREATING"
	EnvStarting EnvState = "STARTING"
	EnvRunning  EnvState = "RUNNING"
	EnvStopping EnvState = "STOPPING"
	EnvStopped  EnvState = "STOPPED"
	EnvError    EnvState = "ERROR"
	EnvUnknown  EnvState = "UNKNOWN"
)

// EnvEventKind is one observed-environment event.
type EnvEventKind string

const (
	EnvCreateAuthorized      EnvEventKind = "create_authorized"
	EnvCreationConfirmed     EnvEventKind = "creation_confirmed"
	EnvStartupAuthorized     EnvEventKind = "startup_authorized"
	EnvReadinessConfirmed    EnvEventKind = "readiness_confirmed"
	EnvStopAuthorized        EnvEventKind = "stop_authorized"
	EnvRuntimeStopped        EnvEventKind = "runtime_stopped"
	EnvRuntimeRemoved        EnvEventKind = "runtime_removed"
	EnvCreationAbsent        EnvEventKind = "creation_absent"
	EnvInspectionUnavailable EnvEventKind = "inspection_unavailable"
	EnvDefinitiveFailure     EnvEventKind = "definitive_failure"
	EnvInspection            EnvEventKind = "inspection"
)

// EnvStates is every observed environment state.
func EnvStates() []EnvState {
	return []EnvState{
		EnvAbsent, EnvCreating, EnvStarting, EnvRunning,
		EnvStopping, EnvStopped, EnvError, EnvUnknown,
	}
}

// EnvEvents is every environment event.
func EnvEvents() []EnvEventKind {
	return []EnvEventKind{
		EnvCreateAuthorized, EnvCreationConfirmed, EnvStartupAuthorized, EnvReadinessConfirmed,
		EnvStopAuthorized, EnvRuntimeStopped, EnvRuntimeRemoved, EnvCreationAbsent, EnvInspectionUnavailable,
		EnvDefinitiveFailure, EnvInspection,
	}
}

// EnvInput is one environment event plus inspection evidence.
type EnvInput struct {
	Kind          EnvEventKind
	Inspected     EnvState
	IdentityMatch bool
}

func knownEnv(state EnvState) bool {
	switch state {
	case EnvAbsent, EnvCreating, EnvStarting, EnvRunning, EnvStopping, EnvStopped, EnvError, EnvUnknown:
		return true
	default:
		return false
	}
}

// ApplyEnv returns the next observed environment state.
func ApplyEnv(state EnvState, in EnvInput) Decision {
	switch in.Kind {
	case EnvInspectionUnavailable:
		return Decision{Class: Valid, Next: string(EnvUnknown)}
	case EnvDefinitiveFailure:
		return Decision{Class: Valid, Next: string(EnvError)}
	case EnvInspection:
		if state != EnvUnknown && state != EnvError {
			return Decision{Class: Unlisted, Next: string(state)}
		}
		if !in.IdentityMatch || !knownEnv(in.Inspected) {
			return Decision{Class: Unlisted, Next: string(state)}
		}
		return Decision{Class: Valid, Next: string(in.Inspected)}
	}
	next, ok := envStep(state, in.Kind)
	if !ok {
		return Decision{Class: Unlisted, Next: string(state)}
	}
	return Decision{Class: Valid, Next: string(next)}
}

func envStep(state EnvState, kind EnvEventKind) (EnvState, bool) {
	switch state {
	case EnvAbsent:
		if kind == EnvCreateAuthorized {
			return EnvCreating, true
		}
	case EnvCreating:
		if kind == EnvCreationConfirmed {
			return EnvStopped, true
		}
		if kind == EnvCreationAbsent {
			return EnvAbsent, true
		}
	case EnvStopped:
		switch kind {
		case EnvStartupAuthorized:
			return EnvStarting, true
		case EnvRuntimeRemoved:
			return EnvAbsent, true
		}
	case EnvStarting:
		if kind == EnvReadinessConfirmed {
			return EnvRunning, true
		}
	case EnvRunning:
		if kind == EnvStopAuthorized {
			return EnvStopping, true
		}
	case EnvStopping:
		if kind == EnvRuntimeStopped {
			return EnvStopped, true
		}
	}
	return "", false
}

// JournalState is an operation state. These names are not job states.
type JournalState string

const (
	OpPending   JournalState = "PENDING"
	OpExecuting JournalState = "EXECUTING"
	OpUncertain JournalState = "UNCERTAIN"
	OpSucceeded JournalState = "SUCCEEDED"
	OpFailed    JournalState = "FAILED"
	OpAborted   JournalState = "ABORTED"
)

// JournalEventKind is one operation event.
type JournalEventKind string

const (
	OpAuthorize         JournalEventKind = "authorize"
	OpWithdraw          JournalEventKind = "withdraw"
	OpVerified          JournalEventKind = "verified"
	OpDefinitiveFail    JournalEventKind = "definitive_failure"
	OpAmbiguous         JournalEventKind = "ambiguous"
	OpDiscovered        JournalEventKind = "discovered"
	OpSafeRetry         JournalEventKind = "safe_retry"
	OpNoEffectPrevented JournalEventKind = "no_effect_prevented"
)

// JournalStates is every operation state.
func JournalStates() []JournalState {
	return []JournalState{OpPending, OpExecuting, OpUncertain, OpSucceeded, OpFailed, OpAborted}
}

// JournalEvents is every operation event.
func JournalEvents() []JournalEventKind {
	return []JournalEventKind{
		OpAuthorize, OpWithdraw, OpVerified, OpDefinitiveFail,
		OpAmbiguous, OpDiscovered, OpSafeRetry, OpNoEffectPrevented,
	}
}

func terminalOp(state JournalState) bool {
	switch state {
	case OpSucceeded, OpFailed, OpAborted:
		return true
	default:
		return false
	}
}

// ApplyJournal returns the next operation state.
// Withdrawal from EXECUTING is rejected.
func ApplyJournal(state JournalState, kind JournalEventKind) Decision {
	if terminalOp(state) {
		return Decision{Class: TerminalPreserved, Next: string(state)}
	}
	next, ok := journalStep(state, kind)
	if !ok {
		return Decision{Class: Unlisted, Next: string(state)}
	}
	return Decision{Class: Valid, Next: string(next)}
}

func journalStep(state JournalState, kind JournalEventKind) (JournalState, bool) {
	switch state {
	case OpPending:
		switch kind {
		case OpAuthorize:
			return OpExecuting, true
		case OpWithdraw:
			return OpAborted, true
		}
	case OpExecuting:
		switch kind {
		case OpVerified:
			return OpSucceeded, true
		case OpDefinitiveFail:
			return OpFailed, true
		case OpAmbiguous:
			return OpUncertain, true
		}
	case OpUncertain:
		switch kind {
		case OpDiscovered:
			return OpSucceeded, true
		case OpSafeRetry:
			return OpExecuting, true
		case OpDefinitiveFail:
			return OpFailed, true
		case OpNoEffectPrevented:
			return OpAborted, true
		}
	}
	return "", false
}

// Identity is the set of values a live report must match.
type Identity struct {
	EnvironmentID string
	Generation    int64
	JobID         string
	AttemptID     string
	Epoch         int64
	Revision      int64
}

// ClassifyIdentity compares a live report with the stored identity.
// An older generation, epoch, or revision is stale. A different attempt, a
// newer generation, or a newer epoch is conflicting. An exact repeat is a
// duplicate. The same epoch with a newer revision is valid.
func ClassifyIdentity(current, report Identity) Class {
	if report.EnvironmentID != current.EnvironmentID || report.JobID != current.JobID {
		return Conflicting
	}
	if report.Generation < current.Generation {
		return Stale
	}
	if report.Generation != current.Generation || report.AttemptID != current.AttemptID {
		return Conflicting
	}
	if report.Epoch < current.Epoch || report.Revision < current.Revision {
		return Stale
	}
	if report.Epoch != current.Epoch {
		return Conflicting
	}
	if report.Revision == current.Revision {
		return Duplicate
	}
	return Valid
}

// AdmissionAllowed reports whether a job submission is legal for the
// observed runtime. Desired state and the slot are checked by the caller.
func AdmissionAllowed(observed EnvState) bool {
	switch observed {
	case EnvRunning, EnvStopped, EnvAbsent, EnvCreating, EnvStarting:
		return true
	default:
		return false
	}
}

// SubmitAllowed reports whether a new job may be recorded.
// A running workload with a generation certificate requires a connected
// supervisor and a certificate that is still valid. Earlier observed
// states keep the M3 rule and leave the job pending.
func SubmitAllowed(observed EnvState, connected, certValid bool) bool {
	if !AdmissionAllowed(observed) {
		return false
	}
	if observed == EnvRunning && (!connected || !certValid) {
		return false
	}
	return true
}

// LaunchAllowed reports whether a pending job may be sent to the launcher.
func LaunchAllowed(connected, certValid bool) bool {
	return connected && certValid
}
