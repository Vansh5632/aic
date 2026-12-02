package journal

import (
	"context"
	"errors"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

func TestCreateAdoptsLabeledContainerAndDoesNotCreate(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "recreate", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "recreate",
		Fingerprint: []byte{1}, Payload: []byte{1}, State: string(lifecycle.OpExecuting),
		OperationType: "RECREATE", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRuntime{found: []Container{{ID: "c1", Running: false, Status: "created"}}}
	launcher := &fakeLauncher{instance: "inst"}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 0 {
		t.Fatalf("create calls %d", fake.creates)
	}
	got, err := db.Queries().GetRuntimeInstance(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if got.ContainerID == nil || *got.ContainerID != "c1" {
		t.Fatalf("container %v", got.ContainerID)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvStopped) {
		t.Fatalf("observed %s", env.ObservedState)
	}
	ops, err := db.Queries().ListOperationsByState(ctx, string(lifecycle.OpSucceeded))
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].ID != "recreate" {
		t.Fatalf("recreate ops %+v", ops)
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	env, err = db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvRunning) || fake.creates != 0 || fake.starts != 1 {
		t.Fatalf("observed %s creates %d starts %d", env.ObservedState, fake.creates, fake.starts)
	}
}

func TestAdoptedRunningContainerDoesNotStartAgain(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRuntime{found: []Container{{ID: "c1", Running: true, Status: "running"}}}
	launcher := &fakeLauncher{instance: "inst"}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvRunning) || fake.creates != 0 || fake.starts != 0 || launcher.hellos == 0 {
		t.Fatalf("observed %s creates %d starts %d hellos %d", env.ObservedState, fake.creates, fake.starts, launcher.hellos)
	}
}

func TestUnknownLookupRefusesCreate(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRuntime{findErr: errors.New("unknown")}
	loop := &Loop{DB: db, Runtime: fake, Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" }}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 0 {
		t.Fatalf("ambiguous lookup created a container")
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvUnknown) {
		t.Fatalf("observed %s", env.ObservedState)
	}
}

func TestChangedLauncherInstanceDoesNotLaunch(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	stored := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, LauncherInstanceID: &stored, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	spec, _ := proto.Marshal(&apiv1.LaunchSpec{Argv: []string{"echo"}})
	logMax := int64(1024)
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{LaunchSpec: spec, LogMaxBytes: &logMax, ID: "j"}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeLauncher{instance: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true, Status: "running"}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.launches != 0 {
		t.Fatalf("launch calls %d", launcher.launches)
	}
}

type fakeRuntime struct {
	found   []Container
	findErr error
	creates int
	starts  int
	stops   int
}

func (f *fakeRuntime) ImageID(context.Context, string) (string, error) { return "sha256:abc", nil }
func (f *fakeRuntime) Create(context.Context, RuntimeSpec) (string, error) {
	f.creates++
	return "new", nil
}
func (f *fakeRuntime) Start(context.Context, string) error {
	f.starts++
	if len(f.found) > 0 {
		f.found[0].Running = true
		f.found[0].Status = "running"
	}
	return nil
}
func (f *fakeRuntime) Stop(context.Context, string, int) error {
	f.stops++
	return nil
}
func (f *fakeRuntime) FindByLabels(context.Context, map[string]string) ([]Container, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return f.found, nil
}
func (f *fakeRuntime) Remove(context.Context, string) error { return nil }
func (f *fakeRuntime) Inspect(context.Context, string) (Container, error) {
	if len(f.found) == 0 {
		return Container{}, errors.New("missing")
	}
	return f.found[0], nil
}

type fakeLauncher struct {
	instance string
	helloErr error
	hellos   int
	launches int
	cancels  int
	inspect  AttemptView
	cancel   AttemptView
}

func (f *fakeLauncher) Hello(context.Context, uint64) (string, error) {
	f.hellos++
	if f.helloErr != nil {
		return "", f.helloErr
	}
	return f.instance, nil
}
func (f *fakeLauncher) InstanceID() string { return f.instance }
func (f *fakeLauncher) Inspect(context.Context, string, string) (AttemptView, error) {
	return f.inspect, nil
}
func (f *fakeLauncher) Launch(context.Context, string, Command) (AttemptView, error) {
	f.launches++
	f.inspect = AttemptView{Present: true, Phase: "RUNNING", GroupEmpty: true}
	return f.inspect, nil
}
func (f *fakeLauncher) Cancel(context.Context, string, string, uint64) (AttemptView, error) {
	f.cancels++
	return f.cancel, nil
}
func (f *fakeLauncher) ReadLog(context.Context, string, string, uint64, uint64) ([]byte, uint64, bool, bool, error) {
	return nil, 0, false, false, nil
}

func TestRunningJobObservationDoesNotLaunch(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "RUNNING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	generation := int64(1)
	if err := db.Queries().InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
		ID: "a", JobID: "j", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: &generation, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	code := int32(0)
	launcher := &fakeLauncher{instance: "inst", inspect: AttemptView{Present: true, Phase: "RUNNING", GroupEmpty: true}}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true, Status: "running"}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || launcher.launches != 0 || fake.creates != 0 || fake.stops != 0 {
		t.Fatalf("status %s launches %d creates %d stops %d", job.Status, launcher.launches, fake.creates, fake.stops)
	}
	launcher.inspect = AttemptView{Present: true, Phase: "EXITED", GroupEmpty: true, ExitCode: &code}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "SUCCEEDED" || launcher.launches != 0 || fake.stops != 0 {
		t.Fatalf("status %s launches %d stops %d", job.Status, launcher.launches, fake.stops)
	}
}

func TestDeadlineExpiryDoesNotInventOutcome(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "CANCELING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	generation := int64(1)
	if err := db.Queries().InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
		ID: "a", JobID: "j", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: &generation, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 0, 0, 30, 0, time.UTC)
	past := now.Add(-time.Second).Format(time.RFC3339Nano)
	if err := db.Queries().InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "cancel",
		Fingerprint: []byte{1}, Payload: []byte{1}, State: "SUCCEEDED",
		OperationType: "CANCEL_JOB", TargetID: "j", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertTermination(ctx, sqlcgen.InsertTerminationParams{
		OperationID: "op", JobID: "j", Reason: "CANCEL",
		JobCancelGraceMs: 10000, RuntimeStopGraceMs: 15000, TerminationVerifyMs: 5000,
		JobCancelDeadline: past, RuntimeStopDeadline: past, VerifyDeadline: past, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeLauncher{
		instance: "inst",
		cancel:   AttemptView{Present: true, Phase: "EXITED", GroupEmpty: false},
	}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true, Status: "running"}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return now }, NewID: func() string { return "finding" },
		Policy: Policy{JobCancel: 10 * time.Second, RuntimeStop: 15 * time.Second, Verify: 5 * time.Second, UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "CANCELING" || env.ObservedState != "RUNNING" || fake.stops != 0 {
		t.Fatalf("status %s observed %s stops %d", job.Status, env.ObservedState, fake.stops)
	}
	findings, err := db.Queries().ListRecoveryFindingsByAttempt(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || findings[0].Exhausted != 0 || findings[0].Finding != "verification deadline passed; outcome not verified" {
		t.Fatalf("findings %+v", findings)
	}
	err = db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j2", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	})
	if err == nil {
		t.Fatal("a new job was accepted while termination was unverified")
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.cancels != 1 {
		t.Fatalf("cancel calls %d", launcher.cancels)
	}
	until, ok := loop.wait["j"]
	if !ok || !until.Before(now.Add(time.Second)) {
		t.Fatalf("retry wait %v", loop.wait)
	}
	now = now.Add(time.Millisecond)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.cancels != 2 {
		t.Fatalf("cancel calls %d", launcher.cancels)
	}
	findings, err = db.Queries().ListRecoveryFindingsByAttempt(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 {
		t.Fatalf("findings %+v", findings)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	env, err = db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "CANCELING" || env.ObservedState == "STOPPED" {
		t.Fatalf("after the deadline status %s observed %s", job.Status, env.ObservedState)
	}
}

func TestHelloFailureDoesNotPersistEpoch(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	runtime, err := db.Queries().GetRuntimeInstance(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	loop := &Loop{DB: db, Now: func() time.Time { return time.Unix(0, 0).UTC() }}
	launcher := &fakeLauncher{instance: "inst"}
	if err := loop.hello(ctx, runtime, launcher); err != nil {
		t.Fatal(err)
	}
	session, err := db.Queries().GetSession(ctx, "rt")
	if err != nil || session.Epoch != 1 {
		t.Fatalf("session %+v err %v", session, err)
	}
	launcher.helloErr = errors.New("attach failed")
	if err := loop.hello(ctx, runtime, launcher); err == nil {
		t.Fatal("expected hello error")
	}
	session, err = db.Queries().GetSession(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if session.Epoch != 1 {
		t.Fatalf("epoch %d", session.Epoch)
	}
}

func TestEmptyLaunchSpecDoesNotSpawn(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeLauncher{instance: "inst"}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "FAILED" || launcher.launches != 0 || launcher.hellos != 0 {
		t.Fatalf("status %s launches %d hellos %d", job.Status, launcher.launches, launcher.hellos)
	}
}

func TestLaunchSpecReachesLauncherWithoutFinishedAt(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := proto.Marshal(&apiv1.LaunchSpec{Argv: []string{"echo"}})
	if err != nil {
		t.Fatal(err)
	}
	logMax := int64(1024)
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{LaunchSpec: spec, LogMaxBytes: &logMax, ID: "j"}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeLauncher{instance: "inst"}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || job.FinishedAt != nil || job.StartedAt == nil || launcher.launches != 1 {
		t.Fatalf("job %+v launches %d", job, launcher.launches)
	}
}

func TestRecordedProcessStartDoesNotFinishJob(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	started := "2020-01-01T00:00:00Z"
	rows, err := db.Queries().UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "CANCELING", StartedAt: &started, ID: "j", Revision: 1,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	loop := &Loop{DB: db, Now: func() time.Time { return time.Unix(50, 0).UTC() }, NewID: func() string { return "id" }}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.applyJob(ctx, job, lifecycle.JobProcessStarted, nil); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "CANCELING" || job.Revision != 2 || job.FinishedAt != nil || job.StartedAt == nil || *job.StartedAt != started {
		t.Fatalf("job %+v", job)
	}
}

func TestFR26TerminalUpdateKeepsStartedAt(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	started := "2020-01-01T00:00:00Z"
	rows, err := db.Queries().UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
		Status: "STARTING", StartedAt: &started, ID: "j", Revision: 1,
	})
	if err != nil || rows != 1 {
		t.Fatal(err)
	}
	loop := &Loop{DB: db, Now: func() time.Time { return time.Unix(50, 0).UTC() }, NewID: func() string { return "id" }}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.applyJob(ctx, job, lifecycle.JobExecutionConfirmed, nil); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || job.FinishedAt != nil || job.StartedAt == nil || *job.StartedAt != started {
		t.Fatalf("running job %+v", job)
	}
	code := int64(0)
	if err := loop.applyJob(ctx, job, lifecycle.JobNaturalSuccess, &code); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "SUCCEEDED" || job.FinishedAt == nil || job.StartedAt == nil || *job.StartedAt != started || job.ExitCode == nil || *job.ExitCode != 0 {
		t.Fatalf("terminal job %+v", job)
	}
}

func seedRunningEnv(t *testing.T, ctx context.Context, db interface{ Queries() *sqlcgen.Queries }) {
	t.Helper()
	q := db.Queries()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	image := "alpine:3"
	cpu, memory, pids := int64(100), int64(1024), int64(16)
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "env",
		DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateEnvironmentConfig(ctx, sqlcgen.UpdateEnvironmentConfigParams{
		DesiredImage: &image, DesiredCpuMillis: &cpu, DesiredMemoryBytes: &memory, DesiredPids: &pids,
		ID: "e", DesiredRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
}
