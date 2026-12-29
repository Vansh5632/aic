package lifecycle

import "testing"

func TestFR26CancelReplyIncompleteNotCanceled(t *testing.T) {
	code := int32(0)
	kind, ok := ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseExited, GroupEmpty: false, ExitCode: &code,
	}, JobCanceling, "CANCEL")
	if ok || kind != "" {
		t.Fatalf("incomplete cancel became %q ok=%v", kind, ok)
	}
	sig := int32(15)
	kind, ok = ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseExited, GroupEmpty: true, EscapedPIDs: []int32{9}, TermSignal: &sig,
	}, JobCanceling, "CANCEL")
	if ok {
		t.Fatalf("escaped pid became %q", kind)
	}
}

func TestFR26NaturalExitDuringCancelStaysNatural(t *testing.T) {
	zero := int32(0)
	kind, ok := ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseExited, GroupEmpty: true, ExitCode: &zero,
	}, JobCanceling, "CANCEL")
	if !ok || kind != JobNaturalSuccess {
		t.Fatalf("got %q ok=%v", kind, ok)
	}
	nonzero := int32(2)
	kind, ok = ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseExited, GroupEmpty: true, ExitCode: &nonzero,
	}, JobCanceling, "CANCEL")
	if !ok || kind != JobNaturalFailure {
		t.Fatalf("got %q ok=%v", kind, ok)
	}
}

func TestFR26SignalWithoutReasonIsNotCanceled(t *testing.T) {
	sig := int32(15)
	_, ok := ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseExited, GroupEmpty: true, TermSignal: &sig,
	}, JobCanceling, "")
	if ok {
		t.Fatal("a signal without a stored reason was classified")
	}
	kind, ok := ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseExited, GroupEmpty: true, TermSignal: &sig,
	}, JobCanceling, "CANCEL")
	if !ok || kind != JobCancelTermination {
		t.Fatalf("got %q ok=%v", kind, ok)
	}
}

func TestFR13RunningProcessConfirmsExecution(t *testing.T) {
	kind, ok := ClassifyLauncherObservation(LauncherObservation{
		Phase: PhaseRunning, GroupEmpty: false,
	}, JobStarting, "")
	if !ok || kind != JobExecutionConfirmed {
		t.Fatalf("running process: %q ok=%v", kind, ok)
	}
}

func TestFR13LaunchOnlyForPendingJobOnRunningRuntime(t *testing.T) {
	if got := NextRuntimeAction(DesiredRunning, EnvRunning, JobPending, true); got != ActionLaunch {
		t.Fatalf("pending job: %s", got)
	}
	if got := NextRuntimeAction(DesiredRunning, EnvRunning, JobRunning, true); got != ActionNone {
		t.Fatalf("running job: %s", got)
	}
	if got := NextRuntimeAction(DesiredRunning, EnvAbsent, JobPending, false); got != ActionCreate {
		t.Fatalf("absent: %s", got)
	}
	if got := NextRuntimeAction(DesiredStopped, EnvRunning, JobRunning, true); got != ActionResolveJob {
		t.Fatalf("stop with job: %s", got)
	}
	if got := NextRuntimeAction(DesiredStopped, EnvRunning, JobRunning, false); got != ActionStop {
		t.Fatalf("stop without job: %s", got)
	}
	if got := NextRuntimeAction(DesiredDeleted, EnvStopped, "", false); got != ActionRemove {
		t.Fatalf("delete stopped: %s", got)
	}
	if got := NextRuntimeAction(DesiredDeleted, EnvAbsent, "", false); got != ActionNone {
		t.Fatalf("delete absent: %s", got)
	}
	if got := NextRuntimeAction(DesiredRunning, EnvUnknown, JobPending, true); got != ActionInspect {
		t.Fatalf("unknown: %s", got)
	}
	if got := NextRuntimeAction(DesiredRunning, EnvCreating, "", false); got != ActionCreate {
		t.Fatalf("creating: %s", got)
	}
	if got := NextRuntimeAction(DesiredStopped, EnvCreating, "", false); got != ActionInspect {
		t.Fatalf("stop during create: %s", got)
	}
	if got := NextRuntimeAction(DesiredDeleted, EnvCreating, "", false); got != ActionInspect {
		t.Fatalf("delete during create: %s", got)
	}
	if got := NextRuntimeAction(DesiredRunning, EnvStarting, "", false); got != ActionStart {
		t.Fatalf("starting: %s", got)
	}
}

func TestADR0011StartsOncePerBootRevisionAndGeneration(t *testing.T) {
	last := StartKey{BootID: "a", Revision: 3, Generation: 1}
	for _, tc := range []struct {
		name                 string
		next                 StartKey
		recorded, tookEffect bool
		want                 bool
	}{
		{"never started", last, false, false, true},
		{"ended in the same boot", last, true, true, false},
		{"start never took effect", last, true, false, true},
		{"new boot", StartKey{"b", 3, 1}, true, true, true},
		{"owner asked again", StartKey{"a", 4, 1}, true, true, true},
		{"recreated", StartKey{"a", 3, 2}, true, true, true},
	} {
		if got := StartAllowed(tc.next, last, tc.recorded, tc.tookEffect); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// A crash or a memory kill ends a job without any request from the platform.
func TestFR26SignalWithoutAnIntentIsAFailure(t *testing.T) {
	sig := int32(9)
	for _, state := range []JobState{JobStarting, JobRunning} {
		kind, ok := ClassifyLauncherObservation(LauncherObservation{
			Phase: PhaseExited, GroupEmpty: true, TermSignal: &sig,
		}, state, "")
		if !ok || kind != JobNaturalFailure {
			t.Fatalf("%s: %q ok=%v", state, kind, ok)
		}
	}
}
