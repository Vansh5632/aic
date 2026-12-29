package lifecycle

import "testing"

type transition struct {
	class Class
	next  string
}

func TestJobMatrix(t *testing.T) {
	allowed := map[JobState]map[JobEventKind]transition{
		JobPending: {
			JobLaunchAuthorized:   {Valid, string(JobStarting)},
			JobPreparationFailed:  {Valid, string(JobFailed)},
			JobCancelVerified:     {Valid, string(JobCanceled)},
			JobTimeoutVerified:    {Valid, string(JobTimedOut)},
			JobCancelRequested:    {Valid, string(JobCanceling)},
			JobPreparationTimeout: {Valid, string(JobCanceling)},
		},
		JobStarting: {
			JobExecutionConfirmed: {Valid, string(JobRunning)},
			JobLaunchFailed:       {Valid, string(JobFailed)},
			JobCancelRequested:    {Valid, string(JobCanceling)},
			JobLaunchTimeout:      {Valid, string(JobCanceling)},
			JobNaturalSuccess:     {Valid, string(JobSucceeded)},
			JobNaturalFailure:     {Valid, string(JobFailed)},
			JobAmbiguousLaunch:    {Ambiguous, string(JobStarting)},
		},
		JobRunning: {
			JobNaturalSuccess:   {Valid, string(JobSucceeded)},
			JobNaturalFailure:   {Valid, string(JobFailed)},
			JobCancelRequested:  {Valid, string(JobCanceling)},
			JobExecutionTimeout: {Valid, string(JobCanceling)},
			JobAmbiguousLaunch:  {Ambiguous, string(JobRunning)},
		},
		JobCanceling: {
			JobNaturalSuccess:     {Valid, string(JobSucceeded)},
			JobNaturalFailure:     {Valid, string(JobFailed)},
			JobLaunchFailed:       {Valid, string(JobFailed)},
			JobProcessStarted:     {Recorded, string(JobCanceling)},
			JobCancelTermination:  {Valid, string(JobCanceled)},
			JobCancelPrevention:   {Valid, string(JobCanceled)},
			JobTimeoutTermination: {Valid, string(JobTimedOut)},
			JobTimeoutPrevention:  {Valid, string(JobTimedOut)},
		},
	}
	for _, state := range JobStates() {
		for _, kind := range JobEvents() {
			got := ApplyJob(state, JobInput{Kind: kind})
			want := transition{Unlisted, string(state)}
			if terminalJob(state) {
				want = transition{TerminalPreserved, string(state)}
			} else if listed, ok := allowed[state][kind]; ok {
				want = listed
			}
			if got.Class != want.class || got.Next != want.next {
				t.Fatalf("%s + %s = %+v, want class %d next %s", state, kind, got, want.class, want.next)
			}
		}
	}
	full := LostEvidence{
		AbsentOrRetired: true, DelayedExecutionPrevented: true,
		NoTrustworthyOutcome: true, SourcesExhausted: true,
	}
	for _, state := range []JobState{JobStarting, JobRunning, JobCanceling} {
		got := ApplyJob(state, JobInput{Kind: JobLostConditions, Lost: full})
		if got.Class != Valid || got.Next != string(JobLost) {
			t.Fatalf("%s lost = %+v", state, got)
		}
	}
	pending := ApplyJob(JobPending, JobInput{Kind: JobLostConditions, Lost: full})
	if pending.Class != Unlisted || pending.Next != string(JobPending) {
		t.Fatalf("PENDING lost = %+v", pending)
	}
}

func TestFR26NaturalSuccessDuringCancel(t *testing.T) {
	got := ApplyJob(JobCanceling, JobInput{Kind: JobNaturalSuccess})
	if got.Class != Valid || got.Next != string(JobSucceeded) {
		t.Fatalf("got %+v", got)
	}
}

func TestFR26TimeoutExpirationDoesNotFinish(t *testing.T) {
	got := ApplyJob(JobRunning, JobInput{Kind: JobExecutionTimeout})
	if got.Next != string(JobCanceling) {
		t.Fatalf("timeout expiration got %s", got.Next)
	}
	got = ApplyJob(JobStarting, JobInput{Kind: JobLaunchTimeout})
	if got.Next != string(JobCanceling) {
		t.Fatalf("launch timeout got %s", got.Next)
	}
}

func TestFR29LostRequiresFourConditions(t *testing.T) {
	partial := ApplyJob(JobRunning, JobInput{Kind: JobLostConditions})
	if partial.Class != Unlisted || partial.Next != string(JobRunning) {
		t.Fatalf("partial evidence got %+v", partial)
	}
	full := LostEvidence{
		AbsentOrRetired: true, DelayedExecutionPrevented: true,
		NoTrustworthyOutcome: true, SourcesExhausted: true,
	}
	got := ApplyJob(JobRunning, JobInput{Kind: JobLostConditions, Lost: full})
	if got.Next != string(JobLost) {
		t.Fatalf("complete evidence got %+v", got)
	}
	pending := ApplyJob(JobPending, JobInput{Kind: JobLostConditions, Lost: full})
	if pending.Class != Unlisted || pending.Next != string(JobPending) {
		t.Fatalf("PENDING lost got %+v", pending)
	}
}

func TestPendingCancelWithoutPrevention(t *testing.T) {
	got := ApplyJob(JobPending, JobInput{Kind: JobCancelRequested})
	if got.Next != string(JobCanceling) {
		t.Fatalf("got %+v", got)
	}
	got = ApplyJob(JobPending, JobInput{Kind: JobPreparationTimeout})
	if got.Next != string(JobCanceling) {
		t.Fatalf("timeout got %+v", got)
	}
}

func TestCancelingLaunchFailure(t *testing.T) {
	got := ApplyJob(JobCanceling, JobInput{Kind: JobLaunchFailed})
	if got.Next != string(JobFailed) {
		t.Fatalf("got %+v", got)
	}
}

func TestCancelingLateProcessStart(t *testing.T) {
	got := ApplyJob(JobCanceling, JobInput{Kind: JobProcessStarted})
	if got.Class != Recorded || got.Next != string(JobCanceling) {
		t.Fatalf("got %+v", got)
	}
}

func TestAmbiguousLaunchPreservesState(t *testing.T) {
	got := ApplyJob(JobStarting, JobInput{Kind: JobAmbiguousLaunch})
	if got.Class != Ambiguous || got.Next != string(JobStarting) {
		t.Fatalf("got %+v", got)
	}
}

func TestEnvironmentMatrix(t *testing.T) {
	// The inspection column passes Inspected STOPPED and a matching identity.
	allowed := map[EnvState]map[EnvEventKind]transition{
		EnvAbsent: {
			EnvCreateAuthorized: {Valid, string(EnvCreating)},
		},
		EnvCreating: {
			EnvCreationConfirmed: {Valid, string(EnvStopped)},
			EnvCreationAbsent:    {Valid, string(EnvAbsent)},
		},
		EnvStopped: {
			EnvStartupAuthorized: {Valid, string(EnvStarting)},
			EnvRuntimeRemoved:    {Valid, string(EnvAbsent)},
		},
		EnvStarting: {
			EnvReadinessConfirmed: {Valid, string(EnvRunning)},
		},
		EnvRunning: {
			EnvStopAuthorized: {Valid, string(EnvStopping)},
		},
		EnvStopping: {
			EnvRuntimeStopped: {Valid, string(EnvStopped)},
		},
	}
	for _, state := range EnvStates() {
		for _, kind := range EnvEvents() {
			got := ApplyEnv(state, EnvInput{Kind: kind, Inspected: EnvStopped, IdentityMatch: true})
			want := transition{Unlisted, string(state)}
			switch kind {
			case EnvInspectionUnavailable:
				want = transition{Valid, string(EnvUnknown)}
			case EnvDefinitiveFailure:
				want = transition{Valid, string(EnvError)}
			case EnvInspection:
				if state == EnvUnknown || state == EnvError {
					want = transition{Valid, string(EnvStopped)}
				}
			default:
				if listed, ok := allowed[state][kind]; ok {
					want = listed
				}
			}
			if got.Class != want.class || got.Next != want.next {
				t.Fatalf("%s + %s = %+v, want class %d next %s", state, kind, got, want.class, want.next)
			}
		}
		mismatch := ApplyEnv(state, EnvInput{Kind: EnvInspection, Inspected: EnvStopped, IdentityMatch: false})
		if mismatch.Class != Unlisted || mismatch.Next != string(state) {
			t.Fatalf("%s mismatched inspection = %+v", state, mismatch)
		}
	}
}

func TestEnvironmentInspectionOnlyFromUnknownOrError(t *testing.T) {
	running := ApplyEnv(EnvRunning, EnvInput{Kind: EnvInspection, Inspected: EnvStopped, IdentityMatch: true})
	if running.Class != Unlisted || running.Next != string(EnvRunning) {
		t.Fatalf("running inspection got %+v", running)
	}
	unknown := ApplyEnv(EnvUnknown, EnvInput{Kind: EnvInspection, Inspected: EnvStopped, IdentityMatch: true})
	if unknown.Class != Valid || unknown.Next != string(EnvStopped) {
		t.Fatalf("unknown inspection got %+v", unknown)
	}
	mismatch := ApplyEnv(EnvError, EnvInput{Kind: EnvInspection, Inspected: EnvStopped, IdentityMatch: false})
	if mismatch.Class != Unlisted {
		t.Fatalf("mismatched identity got %+v", mismatch)
	}
}

func TestJournalMatrix(t *testing.T) {
	allowed := map[JournalState]map[JournalEventKind]transition{
		OpPending: {
			OpAuthorize: {Valid, string(OpExecuting)},
			OpWithdraw:  {Valid, string(OpAborted)},
		},
		OpExecuting: {
			OpVerified:       {Valid, string(OpSucceeded)},
			OpDefinitiveFail: {Valid, string(OpFailed)},
			OpAmbiguous:      {Valid, string(OpUncertain)},
		},
		OpUncertain: {
			OpDiscovered:        {Valid, string(OpSucceeded)},
			OpSafeRetry:         {Valid, string(OpExecuting)},
			OpDefinitiveFail:    {Valid, string(OpFailed)},
			OpNoEffectPrevented: {Valid, string(OpAborted)},
		},
	}
	for _, state := range JournalStates() {
		for _, kind := range JournalEvents() {
			got := ApplyJournal(state, kind)
			want := transition{Unlisted, string(state)}
			if terminalOp(state) {
				want = transition{TerminalPreserved, string(state)}
			} else if listed, ok := allowed[state][kind]; ok {
				want = listed
			}
			if got.Class != want.class || got.Next != want.next {
				t.Fatalf("%s + %s = %+v, want class %d next %s", state, kind, got, want.class, want.next)
			}
		}
	}
}

func TestJournalWithdrawAfterExecutingRejected(t *testing.T) {
	got := ApplyJournal(OpExecuting, OpWithdraw)
	if got.Class != Unlisted || got.Next != string(OpExecuting) {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyIdentity(t *testing.T) {
	current := Identity{EnvironmentID: "e", Generation: 2, JobID: "j", AttemptID: "a", Epoch: 3, Revision: 4}
	if got := ClassifyIdentity(current, current); got != Duplicate {
		t.Fatalf("duplicate got %v", got)
	}
	stale := current
	stale.Epoch = 2
	if got := ClassifyIdentity(current, stale); got != Stale {
		t.Fatalf("stale got %v", got)
	}
	other := current
	other.AttemptID = "b"
	other.Revision = 5
	if got := ClassifyIdentity(current, other); got != Conflicting {
		t.Fatalf("conflict got %v", got)
	}
	next := current
	next.Revision = 5
	if got := ClassifyIdentity(current, next); got != Valid {
		t.Fatalf("newer revision got %v", got)
	}
	newerEpoch := current
	newerEpoch.Epoch = 4
	if got := ClassifyIdentity(current, newerEpoch); got != Conflicting {
		t.Fatalf("newer epoch got %v", got)
	}
	olderGeneration := current
	olderGeneration.Generation = 1
	olderGeneration.Revision = 5
	if got := ClassifyIdentity(current, olderGeneration); got != Stale {
		t.Fatalf("older generation got %v", got)
	}
	newerGeneration := current
	newerGeneration.Generation = 3
	newerGeneration.Epoch = 2
	if got := ClassifyIdentity(current, newerGeneration); got != Conflicting {
		t.Fatalf("newer generation from an older epoch got %v", got)
	}
	otherAttempt := current
	otherAttempt.AttemptID = "b"
	otherAttempt.Epoch = 2
	if got := ClassifyIdentity(current, otherAttempt); got != Conflicting {
		t.Fatalf("different attempt from an older epoch got %v", got)
	}
}

func TestAdmissionObserved(t *testing.T) {
	if !AdmissionAllowed(EnvStopped) || !AdmissionAllowed(EnvCreating) || !AdmissionAllowed(EnvStarting) || !AdmissionAllowed(EnvRunning) {
		t.Fatal("expected those observed states to accept admission")
	}
	if AdmissionAllowed(EnvError) || AdmissionAllowed(EnvUnknown) {
		t.Fatal("ERROR and UNKNOWN must reject admission")
	}
}

func TestADR0012SubmitAndLaunchGates(t *testing.T) {
	if !SubmitAllowed(EnvStopped, false, false) || !SubmitAllowed(EnvAbsent, false, false) || !SubmitAllowed(EnvCreating, false, false) || !SubmitAllowed(EnvStarting, false, false) {
		t.Fatal("a job submitted before the workload is running stays pending")
	}
	if SubmitAllowed(EnvRunning, false, true) || SubmitAllowed(EnvRunning, true, false) || SubmitAllowed(EnvRunning, false, false) {
		t.Fatal("a running workload requires a connected supervisor and a valid certificate")
	}
	if !SubmitAllowed(EnvRunning, true, true) {
		t.Fatal("a connected supervisor with a valid certificate accepts a submit")
	}
	if SubmitAllowed(EnvError, true, true) || SubmitAllowed(EnvUnknown, true, true) {
		t.Fatal("ERROR and UNKNOWN still reject admission")
	}
	if LaunchAllowed(false, true) || LaunchAllowed(true, false) || LaunchAllowed(false, false) {
		t.Fatal("launch waits for both a connection and a valid certificate")
	}
	if !LaunchAllowed(true, true) {
		t.Fatal("launch proceeds when the supervisor is connected and the certificate is valid")
	}
}
