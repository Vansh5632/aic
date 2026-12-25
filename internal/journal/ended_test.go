package journal

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

// endedFixture is a RUNNING environment that this loop started, in boot "a".
type endedFixture struct {
	t        *testing.T
	db       *store.DB
	fake     *fakeRuntime
	launcher *fakeLauncher
	loop     *Loop
}

func newEnded(t *testing.T) *endedFixture {
	t.Helper()
	ctx := context.Background()
	db := openDB(t)
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	f := &endedFixture{
		t: t, db: db,
		fake:     &fakeRuntime{found: []Container{{ID: "c1", Status: "created"}}},
		launcher: &fakeLauncher{instance: "one"},
	}
	n := 0
	f.loop = &Loop{
		DB: db, Runtime: f.fake, BootID: "a",
		Dial: func(context.Context, string) (Launcher, func(), error) {
			if !f.fake.found[0].Running {
				return nil, nil, errors.New("container is not running")
			}
			return f.launcher, func() {}, nil
		},
		Now:   func() time.Time { return time.Unix(0, 0).UTC() },
		NewID: func() string { n++; return fmt.Sprintf("id%d", n) },
	}
	f.passes(3)
	f.want("RUNNING", 1)
	return f
}

func (f *endedFixture) passes(n int) {
	f.t.Helper()
	for i := 0; i < n; i++ {
		if err := f.loop.Pass(context.Background()); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *endedFixture) want(observed string, starts int) {
	f.t.Helper()
	env, err := f.db.Queries().GetEnvironment(context.Background(), "e")
	if err != nil {
		f.t.Fatal(err)
	}
	if env.ObservedState != observed || f.fake.starts != starts {
		f.t.Fatalf("observed %s starts %d, want %s %d", env.ObservedState, f.fake.starts, observed, starts)
	}
}

// die ends the container. The next start has a new launcher process.
func (f *endedFixture) die() {
	f.fake.found[0].Running = false
	f.fake.found[0].Status = "exited"
	f.fake.found[0].ExitCode = 137
	f.launcher.instance += "+"
	f.launcher.inspect = AttemptView{}
}

func (f *endedFixture) job(status string, attempt bool) {
	f.t.Helper()
	ctx := context.Background()
	if err := f.db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: status, Revision: 1, CreatedAt: "t",
	}); err != nil {
		f.t.Fatal(err)
	}
	spec, err := proto.Marshal(&apiv1.LaunchSpec{Argv: []string{"echo"}})
	if err != nil {
		f.t.Fatal(err)
	}
	logMax := int64(1024)
	if err := f.db.Queries().SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{LaunchSpec: spec, LogMaxBytes: &logMax, ID: "j"}); err != nil {
		f.t.Fatal(err)
	}
	if !attempt {
		return
	}
	generation := int64(1)
	if err := f.db.Queries().InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
		ID: "a", JobID: "j", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: &generation, CreatedAt: "t",
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *endedFixture) jobStatus() string {
	f.t.Helper()
	job, err := f.db.Queries().GetJob(context.Background(), "j")
	if err != nil {
		f.t.Fatal(err)
	}
	return job.Status
}

func (f *endedFixture) bumpRevision() {
	f.t.Helper()
	env, err := f.db.Queries().GetEnvironment(context.Background(), "e")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.db.Queries().UpdateEnvironmentDesired(context.Background(), sqlcgen.UpdateEnvironmentDesiredParams{
		DesiredState: "RUNNING", ID: "e", DesiredRevision: env.DesiredRevision,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func TestADR0011CrashLoopStaysStopped(t *testing.T) {
	f := newEnded(t)
	f.die()
	f.passes(5)
	f.want("STOPPED", 1)
	row, err := f.db.Queries().GetEnvironmentStart(context.Background(), "e")
	if err != nil || row.EndedReason != "container exited with code 137" {
		t.Fatalf("reason %q err %v", row.EndedReason, err)
	}
	f.bumpRevision()
	f.passes(3)
	f.want("RUNNING", 2)
}

func TestADR0011NewBootStartsOnce(t *testing.T) {
	f := newEnded(t)
	f.die()
	f.loop.BootID = "b"
	f.passes(3)
	f.want("RUNNING", 2)
	f.die()
	f.passes(3)
	f.want("STOPPED", 2)
}

func TestADR0011DeathDuringStartingStaysStopped(t *testing.T) {
	f := newEnded(t)
	if _, err := f.db.SQL.Exec(`UPDATE environments SET observed_state = 'STARTING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	f.die()
	f.passes(4)
	f.want("STOPPED", 1)
}

func TestADR0011CrashBeforeDockerStartStillStarts(t *testing.T) {
	f := newEnded(t)
	f.die()
	f.bumpRevision()
	t.Setenv("AIC_FAILPOINT", "after_start_intent")
	_ = f.loop.Pass(context.Background())
	if err := f.loop.Pass(context.Background()); !errors.Is(err, ErrCrashed) {
		t.Fatalf("failpoint was not reached: %v", err)
	}
	f.want("STARTING", 1)
	t.Setenv("AIC_FAILPOINT", "")
	f.passes(2)
	f.want("RUNNING", 2)
}

// The attempt may have run, so no later start may send it again.
func TestFR25DeadContainerNeverRepeatsTheAttempt(t *testing.T) {
	for _, status := range []string{"STARTING", "RUNNING", "CANCELING"} {
		for _, observed := range []string{"RUNNING", "UNKNOWN", "STOPPED"} {
			t.Run(status+" "+observed, func(t *testing.T) {
				f := newEnded(t)
				f.job(status, true)
				if _, err := f.db.SQL.Exec(`UPDATE environments SET observed_state = ? WHERE id = 'e'`, observed); err != nil {
					t.Fatal(err)
				}
				f.die()
				f.loop.BootID = "b"
				f.passes(5)
				if got := f.jobStatus(); got != "LOST" {
					t.Fatalf("job %s", got)
				}
				f.want("RUNNING", 2)
				if f.launcher.launches != 0 {
					t.Fatalf("launches %d", f.launcher.launches)
				}
				rows, err := f.db.Queries().ListRecoveryFindingsByAttempt(context.Background(), "a")
				if err != nil || len(rows) != len(recoverySources) {
					t.Fatalf("findings %d err %v", len(rows), err)
				}
			})
		}
	}
}

// A new launcher process has a new id. A job sent after a restart must reach it.
func TestADR0011PendingJobRunsAfterARestart(t *testing.T) {
	f := newEnded(t)
	f.job("PENDING", false)
	f.die()
	f.loop.BootID = "b"
	f.passes(5)
	f.want("RUNNING", 2)
	if f.launcher.launches != 1 || f.jobStatus() != "RUNNING" {
		t.Fatalf("launches %d job %s", f.launcher.launches, f.jobStatus())
	}
}

func TestADR0011FailedInspectionIsNotADeadContainer(t *testing.T) {
	f := newEnded(t)
	f.job("RUNNING", true)
	f.fake.inspectErr = errors.New("docker is unavailable")
	f.passes(3)
	f.want("UNKNOWN", 1)
	if got := f.jobStatus(); got != "RUNNING" {
		t.Fatalf("job %s", got)
	}
	f.fake.inspectErr = nil
	f.passes(2)
	f.want("RUNNING", 1)
}

func TestADR0011MissingContainerStaysStopped(t *testing.T) {
	f := newEnded(t)
	f.job("RUNNING", true)
	f.fake.inspectErr = ErrNotFound
	f.passes(4)
	f.want("STOPPED", 1)
	if got := f.jobStatus(); got != "LOST" {
		t.Fatalf("job %s", got)
	}
	if f.fake.creates != 0 {
		t.Fatalf("creates %d", f.fake.creates)
	}
}

// ADR-0014 keeps the sidecar when only the workload stopped.
func TestADR0011SidecarStopsOnlyWhenTheEnvironmentShould(t *testing.T) {
	f := newEnded(t)
	side := &fakeSidecar{seen: Container{ID: "side", Running: true}}
	f.loop.Sidecars = side
	id := "side"
	if err := f.db.Queries().SetSidecarContainer(context.Background(), sqlcgen.SetSidecarContainerParams{SidecarContainerID: &id, ID: "rt"}); err != nil {
		t.Fatal(err)
	}
	f.fake.found = append(f.fake.found, Container{ID: "side", Running: true, Role: roleSidecar})
	f.die()
	f.passes(2)
	f.want("STOPPED", 1)
	if side.stops != 0 {
		t.Fatalf("sidecar stops %d", side.stops)
	}
	if _, err := f.db.SQL.Exec(`UPDATE environments SET desired_state = 'STOPPED' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	_ = f.loop.Pass(context.Background())
	if side.stops != 1 {
		t.Fatalf("sidecar stops %d", side.stops)
	}
}

// FR-26: a container that already ended was not ended by the cancellation.
func TestFR26DeadContainerIsNotCanceled(t *testing.T) {
	f := newEnded(t)
	f.job("CANCELING", true)
	f.die()
	ctx := context.Background()
	env, err := f.db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := f.db.Queries().GetRuntimeInstance(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	job, err := f.db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.loop.cancelByContainerStop(ctx, env, runtime, job); err != nil {
		t.Fatal(err)
	}
	if f.fake.stops != 0 || f.jobStatus() != "CANCELING" {
		t.Fatalf("stops %d job %s", f.fake.stops, f.jobStatus())
	}
}

// A saved policy from before the reboot must not start a connected container.
func TestVG06StoppedContainerWaitsForTheFirewall(t *testing.T) {
	f := newEnded(t)
	f.die()
	f.loop.BootID = "b"
	ready := false
	f.loop.NetworkPolicy = func(context.Context, string, int64) (bool, error) { return ready, nil }
	f.passes(5)
	if f.fake.starts != 1 {
		t.Fatalf("started %d times behind a closed firewall", f.fake.starts)
	}
	ready = true
	f.passes(3)
	f.want("RUNNING", 2)
	f.die()
	f.passes(3)
	f.want("STOPPED", 2)
}

type stuckExposures struct {
	err   error
	calls int
}

func (s *stuckExposures) RetireEnvironment(context.Context, string, int64, string, time.Time) (bool, error) {
	s.calls++
	return s.err == nil, s.err
}

// A firewall that cannot be changed must not hide that the container died, and
// nothing may start until the release succeeded.
func TestVG06DeathIsRecordedWhileTheFirewallIsBroken(t *testing.T) {
	for _, boot := range []string{"a", "b"} {
		t.Run(boot, func(t *testing.T) {
			f := newEnded(t)
			stuck := &stuckExposures{err: errors.New("helper is broken")}
			f.loop.Exposures = stuck
			f.die()
			f.loop.BootID = boot
			for i := 0; i < 4; i++ {
				_ = f.loop.Pass(context.Background())
			}
			f.want("STOPPED", 1)
			stuck.err = nil
			before := stuck.calls
			f.passes(3)
			if stuck.calls == before {
				t.Fatal("the release was not repeated")
			}
			if boot == "a" {
				f.want("STOPPED", 1)
			} else {
				f.want("RUNNING", 2)
			}
		})
	}
}
