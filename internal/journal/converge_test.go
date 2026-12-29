package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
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
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "PENDING" {
		t.Fatalf("status %s", job.Status)
	}
	if _, err := db.Queries().GetAttemptByJob(ctx, "j"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("attempt: %v", err)
	}
}

func TestFR25StartingWithoutAttemptDoesNotLaunch(t *testing.T) {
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
	spec, _ := proto.Marshal(&apiv1.LaunchSpec{Argv: []string{"echo"}})
	logMax := int64(1024)
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "STARTING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{LaunchSpec: spec, LogMaxBytes: &logMax, ID: "j"}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeLauncher{instance: "inst"}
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
	if job.Status != "FAILED" || launcher.launches != 0 || launcher.hellos != 0 {
		t.Fatalf("status %s launches %d hellos %d", job.Status, launcher.launches, launcher.hellos)
	}
	if _, err := db.Queries().GetAttemptByJob(ctx, "j"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("attempt: %v", err)
	}
}

func TestChangedLauncherInstanceRecordsVerificationFinding(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	stored := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, LauncherInstanceID: &stored, ID: "rt",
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
	launcher := &fakeLauncher{instance: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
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
	if job.Status != "CANCELING" || env.ObservedState != "RUNNING" || launcher.cancels != 0 || fake.stops != 0 {
		t.Fatalf("status %s observed %s cancels %d stops %d", job.Status, env.ObservedState, launcher.cancels, fake.stops)
	}
	findings, err := db.Queries().ListRecoveryFindingsByAttempt(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || findings[0].Exhausted != 0 || findings[0].Finding != "verification deadline passed; outcome not verified" {
		t.Fatalf("findings %+v", findings)
	}
}

type fakeRuntime struct {
	found              []Container
	findErr            error
	inspectErr         error
	mounts             MountInspection
	creates            int
	starts             int
	stops              int
	stopErr            error
	stopHalts          bool
	removeErr          error
	stoppedID          string
	last               RuntimeSpec
	dns                []string
	search             []string
	resolverSet        bool
	inspectResolverErr error
}

func (f *fakeRuntime) ImageID(context.Context, string) (string, error) { return "sha256:abc", nil }
func (f *fakeRuntime) Create(_ context.Context, spec RuntimeSpec) (string, error) {
	f.creates++
	f.last = spec
	return "new", nil
}
func (f *fakeRuntime) Start(context.Context, string) error {
	f.starts++
	if len(f.found) > 0 {
		f.found[0].Running = true
		f.found[0].Status = "running"
		f.found[0].StartedAt = fmt.Sprintf("start %d", f.starts)
	}
	return nil
}
func (f *fakeRuntime) Stop(_ context.Context, id string, _ int) error {
	f.stops++
	f.stoppedID = id
	if f.stopErr != nil {
		return f.stopErr
	}
	if f.stopHalts && len(f.found) > 0 {
		f.found[0].Running = false
		f.found[0].Status = "exited"
	}
	return nil
}
func (f *fakeRuntime) FindByLabels(context.Context, map[string]string) ([]Container, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	return f.found, nil
}
func (f *fakeRuntime) Remove(context.Context, string) error { return f.removeErr }
func (f *fakeRuntime) Inspect(context.Context, string) (Container, error) {
	if f.inspectErr != nil {
		return Container{}, f.inspectErr
	}
	if len(f.found) == 0 {
		return Container{}, errors.New("missing")
	}
	return f.found[0], nil
}
func (f *fakeRuntime) InspectMounts(context.Context, string) (MountInspection, error) {
	return f.mounts, nil
}
func (f *fakeRuntime) InspectResolver(context.Context, string) (ResolverInspection, error) {
	if f.inspectResolverErr != nil {
		return ResolverInspection{}, f.inspectResolverErr
	}
	if f.resolverSet {
		return ResolverInspection{DNS: f.dns, Search: f.search}, nil
	}
	return ResolverInspection{DNS: []string{f.last.Resolver}, Search: []string{"."}}, nil
}

type fakeLauncher struct {
	instance   string
	helloErr   error
	hellos     int
	inspects   int
	launches   int
	cancels    int
	hangCancel bool
	inspect    AttemptView
	cancel     AttemptView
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
	f.inspects++
	return f.inspect, nil
}
func (f *fakeLauncher) Launch(context.Context, string, Command) (AttemptView, error) {
	f.launches++
	f.inspect = AttemptView{Present: true, Phase: "RUNNING", GroupEmpty: true}
	return f.inspect, nil
}
func (f *fakeLauncher) Cancel(ctx context.Context, _, _ string, _ uint64) (AttemptView, error) {
	f.cancels++
	if f.hangCancel {
		<-ctx.Done()
		return AttemptView{}, ctx.Err()
	}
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
	if job.Status != "CANCELING" || env.ObservedState != "RUNNING" || fake.stops != 1 {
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
	if err := loop.hello(ctx, ctx, runtime, launcher); err != nil {
		t.Fatal(err)
	}
	session, err := db.Queries().GetSession(ctx, "rt")
	if err != nil || session.Epoch != 1 {
		t.Fatalf("session %+v err %v", session, err)
	}
	launcher.helloErr = errors.New("attach failed")
	if err := loop.hello(ctx, ctx, runtime, launcher); err == nil {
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

func TestFR13NetworkNotReadyLeavesTheJobPending(t *testing.T) {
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
	admit := false
	loop := &Loop{
		DB: db, Runtime: &fakeRuntime{found: []Container{{ID: container, Running: true}}},
		Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy:       Policy{UID: 1, GID: 1},
		NetworkAdmit: func(context.Context, string, int64) (bool, error) { return admit, nil },
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	_, attemptErr := db.Queries().GetAttemptByJob(ctx, "j")
	if job.Status != "PENDING" || launcher.launches != 0 || !errors.Is(attemptErr, sql.ErrNoRows) {
		t.Fatalf("status %s launches %d attempt %v", job.Status, launcher.launches, attemptErr)
	}
	admit = true
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || launcher.launches != 1 {
		t.Fatalf("job %+v launches %d", job, launcher.launches)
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

type fakeSidecar struct {
	starts int
	stops  int
	seen   Container

	removeErr error
}

func (f *fakeSidecar) Create(context.Context, SidecarSpec) (string, error) { return "side", nil }
func (f *fakeSidecar) Start(context.Context, string) error                 { f.starts++; return nil }
func (f *fakeSidecar) Stop(context.Context, string, int) error             { f.stops++; return nil }
func (f *fakeSidecar) Remove(context.Context, string) error                { return f.removeErr }
func (f *fakeSidecar) Inspect(context.Context, string) (Container, error)  { return f.seen, nil }

func TestSidecarRoleIsNotStoredAsWorkload(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRuntime{found: []Container{
		{ID: "side", Role: roleSidecar},
		{ID: "work", Role: "workload"},
	}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return &fakeLauncher{}, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{LauncherPath: "/aic-launcher"},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	runtime, err := db.Queries().GetRuntimeInstance(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.ContainerID == nil || *runtime.ContainerID != "work" || runtime.SidecarContainerID == nil || *runtime.SidecarContainerID != "side" || fake.creates != 0 {
		t.Fatalf("workload %#v sidecar %#v creates %d", runtime.ContainerID, runtime.SidecarContainerID, fake.creates)
	}
}

func TestFR28SidecarExitLeavesWorkloadRunning(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	seedRunningEnv(t, ctx, db)
	if _, err := db.SQL.Exec(`UPDATE environments SET observed_state = 'RUNNING' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	container, side := "c1", "s1"
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: &container, ID: "rt"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetSidecarContainer(ctx, sqlcgen.SetSidecarContainerParams{SidecarContainerID: &side, ID: "rt"}); err != nil {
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
	if err := db.Queries().InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
		RuntimeInstanceID: "rt", SessionID: "sess", Epoch: 3, SupervisorInstanceID: "side", Connected: 1, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	sideFake := &fakeSidecar{seen: Container{ID: side, Running: false, Role: roleSidecar}}
	fake := &fakeRuntime{found: []Container{{ID: container, Running: true, Role: "workload"}}}
	launcher := &fakeLauncher{instance: "inst", inspect: AttemptView{Present: true, Phase: "RUNNING", GroupEmpty: true}}
	loop := &Loop{
		DB: db, Runtime: fake, Sidecars: sideFake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return now }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := db.Queries().GetSupervisorSession(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != "RUNNING" || job.Status != "RUNNING" || fake.stops != 0 || sideFake.starts != 0 || sess.Connected != 0 {
		t.Fatalf("observed %s job %s stops %d sidecar starts %d connected %d", env.ObservedState, job.Status, fake.stops, sideFake.starts, sess.Connected)
	}
}

func TestADR0012LaunchWaitsForSupervisor(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	launcher := seedPendingLaunch(t, ctx, db, now.Add(time.Hour))
	fake := &fakeRuntime{found: []Container{{ID: "c1", Running: true}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return now }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.launches != 0 {
		t.Fatalf("launches %d", launcher.launches)
	}
	if err := db.Queries().InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
		RuntimeInstanceID: "rt", SessionID: "sess", Epoch: 1, SupervisorInstanceID: "side", Connected: 1, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if launcher.launches != 1 {
		t.Fatalf("launches %d", launcher.launches)
	}
}

func TestADR0012ExpiredCertBlocksLaunch(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	launcher := seedPendingLaunch(t, ctx, db, now.Add(-time.Minute))
	if err := db.Queries().InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
		RuntimeInstanceID: "rt", SessionID: "sess", Epoch: 1, SupervisorInstanceID: "side", Connected: 1, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	fake := &fakeRuntime{found: []Container{{ID: "c1", Running: true}}}
	loop := &Loop{
		DB: db, Runtime: fake, Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return now }, NewID: func() string { return "id" },
		Policy: Policy{UID: 1, GID: 1},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if launcher.launches != 0 || job.Status != "PENDING" {
		t.Fatalf("launches %d status %s", launcher.launches, job.Status)
	}
}

func seedPendingLaunch(t *testing.T, ctx context.Context, db interface {
	Queries() *sqlcgen.Queries
}, until time.Time) *fakeLauncher {
	t.Helper()
	seedRunningEnv(t, ctx, db)
	q := db.Queries()
	if _, err := q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{ObservedState: "RUNNING", ID: "e"}); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: &container, ID: "rt"}); err != nil {
		t.Fatal(err)
	}
	serial := "abc"
	untilText := until.UTC().Format(time.RFC3339Nano)
	if err := q.SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
		SidecarCertSerial: &serial, SidecarCertNotAfter: &untilText, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := proto.Marshal(&apiv1.LaunchSpec{Argv: []string{"echo"}})
	if err != nil {
		t.Fatal(err)
	}
	logMax := int64(1024)
	if err := q.InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{LaunchSpec: spec, LogMaxBytes: &logMax, ID: "j"}); err != nil {
		t.Fatal(err)
	}
	return &fakeLauncher{instance: "inst"}
}

type fakeMounts struct {
	match    bool
	unknown  bool
	detached bool
}

func (f *fakeMounts) Plan(context.Context, string, string) (MountPlan, error) {
	return MountPlan{}, nil
}
func (f *fakeMounts) CommitPlan(context.Context, string, int64, MountPlan) error { return nil }
func (f *fakeMounts) RecordMounts(context.Context, string, int64, MountInspection) (bool, error) {
	return f.match, nil
}
func (f *fakeMounts) MarkUnknown(context.Context, string) error { f.unknown = true; return nil }
func (f *fakeMounts) MountsVerified(context.Context, string) (bool, error) {
	return false, nil
}
func (f *fakeMounts) NoteDetached(context.Context, string) error       { f.detached = true; return nil }
func (f *fakeMounts) ReleaseEnvironment(context.Context, string) error { return nil }
func (f *fakeMounts) FinishRevokes(context.Context) error              { return nil }
func (f *fakeMounts) Reconcile(context.Context) error                  { return nil }
func (f *fakeMounts) JobIdentity(context.Context, string) (uint32, uint32, bool, error) {
	return 0, 0, false, nil
}

func TestFR46MountMismatchFailsTheRuntime(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	container := "c1"
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: &container, ID: "rt"}); err != nil {
		t.Fatal(err)
	}
	mounts := &fakeMounts{}
	loop := &Loop{
		DB: db, Runtime: &fakeRuntime{inspectErr: ErrNotFound}, Mounts: mounts,
		Now: time.Now, NewID: func() string { return "n" },
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := db.Queries().GetRuntimeInstance(ctx, "rt")
	if err != nil {
		t.Fatal(err)
	}
	if err := loop.verifyMounts(ctx, env, runtime); err == nil {
		t.Fatal("mismatch was accepted")
	}
	env, err = db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvError) || !mounts.unknown || !mounts.detached {
		t.Fatalf("state %s unknown %v detached %v", env.ObservedState, mounts.unknown, mounts.detached)
	}
}

// A crash after Docker removed the containers and before ABSENT was recorded
// leaves nothing to remove. The delete must still finish, and only then.
func TestADR0011DeleteFinishesWhenContainersAreAlreadyGone(t *testing.T) {
	broken := errors.New("docker unavailable")
	for _, tc := range []struct {
		name      string
		removeErr error
		found     []Container
		want      string
		ok        bool
	}{
		{"already removed", ErrNotFound, nil, "ABSENT", true},
		{"remove failed", broken, nil, "STOPPED", false},
		{"labeled container remains", ErrNotFound, []Container{{ID: "other", Role: "workload"}}, "STOPPED", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openDB(t)
			ctx := context.Background()
			seedRunningEnv(t, ctx, db)
			q := db.Queries()
			if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
				ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
			}); err != nil {
				t.Fatal(err)
			}
			container, side := "c1", "side"
			if err := q.SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: &container, ID: "rt"}); err != nil {
				t.Fatal(err)
			}
			if err := q.SetSidecarContainer(ctx, sqlcgen.SetSidecarContainerParams{SidecarContainerID: &side, ID: "rt"}); err != nil {
				t.Fatal(err)
			}
			if _, err := q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
				ObservedState: "STOPPED", ID: "e",
			}); err != nil {
				t.Fatal(err)
			}
			loop := &Loop{
				DB: db, Runtime: &fakeRuntime{found: tc.found, inspectErr: ErrNotFound, removeErr: tc.removeErr},
				Sidecars: &fakeSidecar{removeErr: tc.removeErr}, Mounts: &fakeMounts{},
				Now: time.Now, NewID: func() string { return "n" },
			}
			env, err := q.GetEnvironment(ctx, "e")
			if err != nil {
				t.Fatal(err)
			}
			env.DesiredState = lifecycle.DesiredDeleted
			runtime, err := q.GetRuntimeInstance(ctx, "rt")
			if err != nil {
				t.Fatal(err)
			}
			if err := loop.remove(ctx, env, runtime); (err == nil) != tc.ok {
				t.Fatalf("remove: %v", err)
			}
			env, err = q.GetEnvironment(ctx, "e")
			if err != nil {
				t.Fatal(err)
			}
			if env.ObservedState != tc.want {
				t.Fatalf("observed %s, want %s", env.ObservedState, tc.want)
			}
		})
	}
}

// chargingCapacity records ReserveRuntime and writes a charged row for that generation.
// The journal package cannot import admission, so this stands in for the ledger.
type chargingCapacity struct {
	q           *sqlcgen.Queries
	generations []int64
}

func (c *chargingCapacity) ReserveRuntime(ctx context.Context, projectID, environmentID string, generation, cpu, memory, pids, swap int64) error {
	c.generations = append(c.generations, generation)
	opID := fmt.Sprintf("op-charge-%d", generation)
	if err := c.q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: opID, ScopeType: "PROJECT", ScopeID: projectID, IdempotencyKey: fmt.Sprintf("runtime/%s/%d", environmentID, generation),
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "SUCCEEDED",
		OperationType: "RESERVE_RUNTIME", TargetID: environmentID, Revision: 1, CreatedAt: "t",
	}); err != nil {
		return err
	}
	return c.q.InsertRuntimeAllocation(ctx, sqlcgen.InsertRuntimeAllocationParams{
		ID: fmt.Sprintf("alloc-%d", generation), EnvironmentID: environmentID, ProjectID: projectID,
		RuntimeGeneration: generation, OperationID: opID,
		PolicyGeneration: 1, BudgetGeneration: 1, CpuMillis: cpu, MemoryBytes: memory, Pids: pids, SwapBytes: swap,
		State: string(lifecycle.AllocReserved), CreatedAt: "t",
	})
}

func (c *chargingCapacity) Advance(context.Context, string, int64, lifecycle.AllocEvent) error {
	return nil
}

func (c *chargingCapacity) Admitted(context.Context, string, int64) (bool, error) {
	return true, nil
}

func TestFR94ReleasedEmptyContainerAllocatesTheNextCharge(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	q := db.Queries()
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	empty := ""
	if err := q.SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: &empty, ID: "rt"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op-released", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "runtime/e/1",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "SUCCEEDED",
		OperationType: "RESERVE_RUNTIME", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertRuntimeAllocation(ctx, sqlcgen.InsertRuntimeAllocationParams{
		ID: "alloc-released", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: 1, OperationID: "op-released",
		PolicyGeneration: 1, BudgetGeneration: 1, CpuMillis: 100, MemoryBytes: 1024, Pids: 16, SwapBytes: 0,
		State: string(lifecycle.AllocReleased), CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	capacity := &chargingCapacity{q: q}
	n := 0
	loop := &Loop{
		DB: db, Runtime: &fakeRuntime{}, Capacity: capacity,
		Now:    func() time.Time { return time.Unix(0, 0).UTC() },
		NewID:  func() string { n++; return fmt.Sprintf("id-%d", n) },
		Policy: Policy{LauncherPath: "/aic-launcher"},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(capacity.generations) != 1 || capacity.generations[0] != 2 {
		t.Fatalf("reserved generations %v", capacity.generations)
	}
	latest, err := q.GetLatestRuntime(ctx, "e")
	if err != nil || latest.Generation != 2 || latest.ID == "rt" {
		t.Fatalf("latest %+v err %v", latest, err)
	}
	rows, err := q.ListChargedRuntimeAllocations(ctx)
	if err != nil || len(rows) != 1 || rows[0].RuntimeGeneration != 2 || rows[0].State == string(lifecycle.AllocReleased) {
		t.Fatalf("charged %+v err %v", rows, err)
	}
	released, err := q.GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{EnvironmentID: "e", RuntimeGeneration: 1})
	if err != nil || released.State != string(lifecycle.AllocReleased) {
		t.Fatalf("released %+v err %v", released, err)
	}
}

func seedReadyLaunch(t *testing.T, ctx context.Context, db *store.DB, now time.Time) *fakeLauncher {
	t.Helper()
	launcher := seedPendingLaunch(t, ctx, db, now.Add(time.Hour))
	if err := db.Queries().InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
		RuntimeInstanceID: "rt", SessionID: "sess", Epoch: 1, SupervisorInstanceID: "side", Connected: 1, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	return launcher
}

func launchLoop(db *store.DB, launcher *fakeLauncher, now time.Time) *Loop {
	return &Loop{
		DB: db, Runtime: &fakeRuntime{found: []Container{{ID: "c1", Running: true, Status: "running"}}},
		Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return now }, NewID: func() string { return "attempt-1" },
		Policy: Policy{UID: 1, GID: 1},
	}
}

// Crash after the attempt row is committed and before Inspect or Launch.
// Recovery may send that attempt once, because the launcher still has no record of it.
func TestFR25AfterAttemptCommitLaunchesOnce(t *testing.T) {
	t.Setenv("AIC_FAILPOINT", "after_attempt_commit")
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	launcher := seedReadyLaunch(t, ctx, db, now)
	loop := launchLoop(db, launcher, now)
	if err := loop.Pass(ctx); !errors.Is(err, ErrCrashed) {
		t.Fatalf("got %v", err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := db.Queries().GetAttemptByJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "STARTING" || attempt.ID == "" || launcher.inspects != 0 || launcher.launches != 0 {
		t.Fatalf("status %s attempt %s inspects %d launches %d", job.Status, attempt.ID, launcher.inspects, launcher.launches)
	}
	t.Setenv("AIC_FAILPOINT", "")
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	again, err := db.Queries().GetAttemptByJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || again.ID != attempt.ID || launcher.launches != 1 {
		t.Fatalf("status %s attempt %s launches %d", job.Status, again.ID, launcher.launches)
	}
}

// Crash after a terminal launcher observation and before the job row is updated.
// Recovery records that observation and does not launch the attempt again.
func TestFR25AfterCompletionObserveDoesNotRelaunch(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	launcher := seedReadyLaunch(t, ctx, db, now)
	loop := launchLoop(db, launcher, now)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	attempt, err := db.Queries().GetAttemptByJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	code := int32(0)
	launcher.inspect = AttemptView{Present: true, Phase: "EXITED", GroupEmpty: true, ExitCode: &code}
	t.Setenv("AIC_FAILPOINT", "after_completion_observe")
	if err := loop.Pass(ctx); !errors.Is(err, ErrCrashed) {
		t.Fatalf("got %v", err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || launcher.launches != 1 {
		t.Fatalf("status %s launches %d", job.Status, launcher.launches)
	}
	t.Setenv("AIC_FAILPOINT", "")
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err = db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	again, err := db.Queries().GetAttemptByJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "SUCCEEDED" || again.ID != attempt.ID || launcher.launches != 1 {
		t.Fatalf("status %s attempt %s launches %d", job.Status, again.ID, launcher.launches)
	}
}

// A STARTING job whose launcher already has the attempt is observed, not launched again.
func TestFR25StartingPresentAttemptDoesNotLaunchAgain(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	launcher := seedReadyLaunch(t, ctx, db, now)
	if _, err := db.SQL.Exec(`UPDATE jobs SET status = 'STARTING' WHERE id = 'j'`); err != nil {
		t.Fatal(err)
	}
	generation := int64(1)
	if err := db.Queries().InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
		ID: "attempt-1", JobID: "j", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: &generation, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	launcher.inspect = AttemptView{Present: true, Phase: "RUNNING", GroupEmpty: true}
	loop := launchLoop(db, launcher, now)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" || launcher.launches != 0 || launcher.inspects == 0 {
		t.Fatalf("status %s inspects %d launches %d", job.Status, launcher.inspects, launcher.launches)
	}
}

// advancingCapacity applies allocation events. The no-op fake cannot show a release.
type advancingCapacity struct{ q *sqlcgen.Queries }

func (c *advancingCapacity) ReserveRuntime(context.Context, string, string, int64, int64, int64, int64, int64) error {
	return nil
}

func (c *advancingCapacity) Admitted(context.Context, string, int64) (bool, error) {
	return true, nil
}

func (c *advancingCapacity) Advance(ctx context.Context, environmentID string, generation int64, event lifecycle.AllocEvent) error {
	row, err := c.q.GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
		EnvironmentID: environmentID, RuntimeGeneration: generation,
	})
	if err != nil {
		return err
	}
	decision := lifecycle.ApplyAllocation(lifecycle.AllocState(row.State), event)
	if decision.Class != lifecycle.Valid {
		return fmt.Errorf("allocation %s %s", row.State, event)
	}
	_, err = c.q.UpdateRuntimeAllocationState(ctx, sqlcgen.UpdateRuntimeAllocationStateParams{
		State: decision.Next, ID: row.ID, State_2: row.State,
	})
	return err
}

func seedCreatingStop(t *testing.T, ctx context.Context, db *store.DB, charge string) {
	t.Helper()
	seedRunningEnv(t, ctx, db)
	q := db.Queries()
	if _, err := q.UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
		DesiredState: "STOPPED", DesiredRevision: 2, ID: "e",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: "CREATING", ID: "e",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if charge == "" {
		return
	}
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op-charge", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "runtime/e/1",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "SUCCEEDED",
		OperationType: "RESERVE_RUNTIME", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertRuntimeAllocation(ctx, sqlcgen.InsertRuntimeAllocationParams{
		ID: "alloc-1", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: 1, OperationID: "op-charge",
		PolicyGeneration: 1, BudgetGeneration: 1, CpuMillis: 100, MemoryBytes: 1024, Pids: 16,
		State: charge, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestADR0011StopDuringCreateReturnsToAbsentWhenNoContainerExists(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedCreatingStop(t, ctx, db, string(lifecycle.AllocProvisioning))
	fake := &fakeRuntime{}
	loop := &Loop{
		DB: db, Runtime: fake, Capacity: &advancingCapacity{q: db.Queries()},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvAbsent) {
		t.Fatalf("observed %s", env.ObservedState)
	}
	if fake.creates != 0 {
		t.Fatalf("create calls %d", fake.creates)
	}
	row, err := db.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
		EnvironmentID: "e", RuntimeGeneration: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.State != string(lifecycle.AllocReleased) {
		t.Fatalf("allocation %s", row.State)
	}
}

func TestADR0011StopDuringCreateConfirmsAFoundContainer(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedCreatingStop(t, ctx, db, "")
	fake := &fakeRuntime{found: []Container{{ID: "c1", Running: false, Status: "created"}}}
	loop := &Loop{
		DB: db, Runtime: fake,
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	env, err := db.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvStopped) {
		t.Fatalf("observed %s", env.ObservedState)
	}
	if fake.creates != 0 {
		t.Fatalf("create calls %d", fake.creates)
	}
}
