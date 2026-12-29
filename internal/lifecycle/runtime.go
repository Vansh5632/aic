package lifecycle

// RuntimeAction is the next external step for one environment.
// It does not add a state.
type RuntimeAction string

const (
	ActionNone       RuntimeAction = "none"
	ActionCreate     RuntimeAction = "create"
	ActionStart      RuntimeAction = "start"
	ActionLaunch     RuntimeAction = "launch"
	ActionResolveJob RuntimeAction = "resolve_job"
	ActionStop       RuntimeAction = "stop"
	ActionRemove     RuntimeAction = "remove"
	ActionInspect    RuntimeAction = "inspect"
)

const (
	DesiredRunning = "RUNNING"
	DesiredStopped = "STOPPED"
	DesiredDeleted = "DELETED"
)

// NextRuntimeAction encodes the ADR-0011 desired-versus-observed table.
// job is consulted only when hasJob is true, and only for a non-terminal job.
func NextRuntimeAction(desired string, observed EnvState, job JobState, hasJob bool) RuntimeAction {
	if observed == EnvUnknown || observed == EnvError {
		return ActionInspect
	}
	active := hasJob && !terminalJob(job)
	switch desired {
	case DesiredRunning:
		return runningAction(observed, job, active)
	case DesiredStopped:
		return stoppingAction(observed, active, false)
	case DesiredDeleted:
		return stoppingAction(observed, active, true)
	default:
		return ActionInspect
	}
}

func runningAction(observed EnvState, job JobState, active bool) RuntimeAction {
	switch observed {
	case EnvAbsent, EnvCreating:
		return ActionCreate
	case EnvStopped, EnvStarting:
		return ActionStart
	case EnvRunning:
		if active && (job == JobPending || job == JobStarting) {
			return ActionLaunch
		}
		return ActionNone
	case EnvStopping:
		if active {
			return ActionResolveJob
		}
		return ActionStop
	default:
		return ActionInspect
	}
}

func stoppingAction(observed EnvState, active bool, remove bool) RuntimeAction {
	switch observed {
	case EnvAbsent:
		if remove {
			return ActionNone
		}
		return ActionNone
	case EnvCreating:
		// Stop or delete during create. The journal inspects, then confirms
		// the container or records that none exists.
		return ActionInspect
	case EnvStopped:
		if remove {
			return ActionRemove
		}
		return ActionNone
	default:
		if active {
			return ActionResolveJob
		}
		return ActionStop
	}
}

// StartKey identifies one authorized start of an environment.
type StartKey struct {
	BootID     string
	Revision   int64
	Generation int64
}

// StartAllowed reports whether a runtime that is not running may be started.
// It starts once per host boot, desired revision, and generation. A recorded
// start that never took effect may be repeated.
func StartAllowed(next, last StartKey, recorded, tookEffect bool) bool {
	return !recorded || next != last || !tookEffect
}

// LauncherObservation is the launcher evidence the classifier needs.
// It is not a protobuf type.
type LauncherObservation struct {
	Phase       string
	GroupEmpty  bool
	EscapedPIDs []int32
	ExitCode    *int32
	TermSignal  *int32
}

const (
	PhaseAccepted    = "ACCEPTED"
	PhaseRunning     = "RUNNING"
	PhaseStartFailed = "START_FAILED"
	PhaseExited      = "EXITED"
)

// ClassifyLauncherObservation maps launcher evidence to a job event.
// The bool is false when the evidence does not authorize a transition.
// A running process confirms execution while its group is still occupied.
// A non-empty process group, or any escaped pid, is incomplete cleanup
// and is not a terminal event.
func ClassifyLauncherObservation(obs LauncherObservation, job JobState, reason string) (JobEventKind, bool) {
	switch obs.Phase {
	case PhaseRunning:
		if job == JobStarting {
			return JobExecutionConfirmed, true
		}
		if job == JobCanceling {
			return JobProcessStarted, true
		}
		return "", false
	case PhaseStartFailed, PhaseExited:
		if !obs.GroupEmpty || len(obs.EscapedPIDs) > 0 {
			return "", false
		}
		if obs.Phase == PhaseStartFailed {
			return JobLaunchFailed, true
		}
		return classifyExit(obs, job, reason)
	default:
		return "", false
	}
}

func classifyExit(obs LauncherObservation, job JobState, reason string) (JobEventKind, bool) {
	if obs.ExitCode != nil {
		if *obs.ExitCode == 0 {
			return JobNaturalSuccess, true
		}
		return JobNaturalFailure, true
	}
	if obs.TermSignal == nil {
		return "", false
	}
	switch reason {
	case "CANCEL":
		return JobCancelTermination, true
	case "TIMEOUT":
		return JobTimeoutTermination, true
	}
	// Without a termination intent, a process ended by a signal is an
	// unsuccessful natural exit. With one, the cause is not established here.
	if job == JobCanceling {
		return "", false
	}
	return JobNaturalFailure, true
}
