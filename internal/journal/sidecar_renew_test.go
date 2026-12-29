package journal

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"github.com/vansh5632/aic/internal/supervisor"
	"google.golang.org/protobuf/proto"
)

func TestFR20RenewFingerprintIncludesSerial(t *testing.T) {
	first, err := Fingerprint(&apiv1.OperationRequest{
		OperationType: opSidecarCertRenew, TargetId: "rt", SidecarCertSerial: "aa",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Fingerprint(&apiv1.OperationRequest{
		OperationType: opSidecarCertRenew, TargetId: "rt", SidecarCertSerial: "bb",
	})
	if err != nil {
		t.Fatal(err)
	}
	if bytesEqual(first, second) {
		t.Fatal("fingerprint ignored the serial being replaced")
	}
}

func TestFR20RenewDoesNotRunOutsideWindow(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(2*time.Hour), "RUNNING", "RUNNING")
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues != 0 {
		t.Fatalf("Issue called %d times outside the window", env.issuer.issues)
	}
	if env.serial(t) != env.oldSerial {
		t.Fatal("serial changed outside the window")
	}
	if env.renewOps(t) != 0 {
		t.Fatal("renewal operation recorded outside the window")
	}
}

func TestFR20RenewRecordsOperationBeforeWrite(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	t.Setenv("AIC_FAILPOINT", "after_sidecar_renew_intent")
	err := env.loop.Pass(context.Background())
	if err == nil {
		t.Fatal("failpoint did not stop the renewal")
	}
	if env.issuer.issues != 0 {
		t.Fatal("certificate was written before intent")
	}
	if env.serial(t) != env.oldSerial {
		t.Fatal("serial changed before the file write")
	}
	if env.renewOps(t) != 1 {
		t.Fatal("intent was not recorded")
	}
}

func TestFR20RenewInsideWindow(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) == env.oldSerial {
		t.Fatal("serial did not change inside the window")
	}
	if env.issuer.issues != 1 {
		t.Fatalf("Issue calls %d", env.issuer.issues)
	}
	runtime, err := env.db.Queries().GetRuntimeInstance(context.Background(), "rt")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.Generation != 1 || runtime.ID != "rt" {
		t.Fatalf("runtime %+v", runtime)
	}
}

func TestFR20ExpiredCertificateIsRenewed(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(-time.Minute), "RUNNING", "RUNNING")
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	runtime, err := env.db.Queries().GetRuntimeInstance(context.Background(), "rt")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.SidecarCertSerial == nil || *runtime.SidecarCertSerial == env.oldSerial {
		t.Fatal("expired certificate was not renewed")
	}
	until, err := time.Parse(time.RFC3339Nano, *runtime.SidecarCertNotAfter)
	if err != nil {
		t.Fatal(err)
	}
	if !until.After(time.Now()) {
		t.Fatalf("renewed not_after %s", until)
	}
}

func TestFR20StoppedRuntimeIsRenewed(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "STOPPED", "STOPPED")
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) == env.oldSerial {
		t.Fatal("stopped runtime was not renewed")
	}
	if env.sidecar.starts != 0 {
		t.Fatalf("sidecar starts %d", env.sidecar.starts)
	}
}

func TestFR20RenewKeepsGenerationAndRuntimeID(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	runtime, err := env.db.Queries().GetRuntimeInstance(context.Background(), "rt")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.ID != "rt" || runtime.Generation != 1 {
		t.Fatalf("runtime %s generation %d", runtime.ID, runtime.Generation)
	}
	if runtime.ContainerID == nil || *runtime.ContainerID != "c1" {
		t.Fatalf("workload container %v", runtime.ContainerID)
	}
}

func TestFR20RenewCertFailpointLeavesOldSerial(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	t.Setenv("AIC_FAILPOINT", "after_sidecar_renew_cert")
	if err := env.loop.Pass(context.Background()); err == nil {
		t.Fatal("failpoint did not stop the renewal")
	}
	if env.serial(t) != env.oldSerial {
		t.Fatal("database serial changed before the observation")
	}
	seen, err := env.auth.InspectClient("rt", 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Serial == env.oldSerial {
		t.Fatal("files were not replaced before the failpoint")
	}
}

func TestFR20AdoptPairAfterCrashBetweenFilesAndDatabase(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	issued, err := env.auth.Issue("rt", 1)
	if err != nil {
		t.Fatal(err)
	}
	env.insertRenewOp(t, env.oldSerial)
	before := env.issuer.issues
	if err := env.loop.renewSidecarCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues != before {
		t.Fatal("adopted pair was issued again")
	}
	if env.serial(t) != issued.Serial {
		t.Fatalf("serial %s, want adopted %s", env.serial(t), issued.Serial)
	}
}

func TestFR20RejectAdoptWhenKeyDoesNotMatch(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	other, err := env.auth.Issue("other", 1)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(other.Dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.auth.Dir("rt"), "client.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	env.insertRenewOp(t, env.oldSerial)
	if err := env.loop.renewSidecarCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues == 0 {
		t.Fatal("mismatched pair was adopted")
	}
	if env.serial(t) == env.oldSerial {
		t.Fatal("mismatched pair left the old serial in place")
	}
	if _, err := env.auth.InspectClient("rt", 1); err != nil {
		t.Fatal(err)
	}
}

func TestFR20RejectAdoptWhenGenerationDiffers(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	if _, err := env.auth.Issue("rt", 2); err != nil {
		t.Fatal(err)
	}
	env.insertRenewOp(t, env.oldSerial)
	if err := env.loop.renewSidecarCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	seen, err := env.auth.InspectClient("rt", 1)
	if err != nil {
		t.Fatal(err)
	}
	if env.serial(t) != seen.Serial {
		t.Fatal("database serial does not match the reissued pair")
	}
}

func TestFR20RejectAdoptWhenRuntimeDiffers(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	other, err := env.auth.Issue("other", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"client.crt", "client.key", "ca.crt"} {
		body, err := os.ReadFile(filepath.Join(other.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(env.auth.Dir("rt"), name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env.insertRenewOp(t, env.oldSerial)
	if err := env.loop.renewSidecarCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.auth.InspectClient("rt", 1); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) == env.oldSerial {
		t.Fatal("pair for another runtime was adopted")
	}
}

func TestFR20RejectAdoptWhenSignedByAnotherCA(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	foreign, err := supervisor.Open(t.TempDir(), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := foreign.Issue("rt", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"client.crt", "client.key", "ca.crt"} {
		body, err := os.ReadFile(filepath.Join(issued.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(env.auth.Dir("rt"), name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env.insertRenewOp(t, env.oldSerial)
	if err := env.loop.renewSidecarCertificates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.auth.InspectClient("rt", 1); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) == env.oldSerial {
		t.Fatal("pair from another authority was adopted")
	}
}

func TestFR21StoredSerialUnchangedUntilDatabaseUpdate(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	t.Setenv("AIC_FAILPOINT", "after_sidecar_renew_cert")
	_ = env.loop.Pass(context.Background())
	if env.serial(t) != env.oldSerial {
		t.Fatal("stored serial changed before the database update")
	}
}

func TestFR66RenewSkippedWhenBarrierClosed(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	if _, err := env.db.Queries().CloseMaintenanceBarrier(context.Background(), sqlcgen.CloseMaintenanceBarrierParams{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) != env.oldSerial || env.renewOps(t) != 0 {
		t.Fatal("renewal ran while the barrier was closed")
	}
}

func TestFR65RenewSkippedWhenRestorePending(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	if _, err := env.db.Queries().SetRestorePending(context.Background(), sqlcgen.SetRestorePendingParams{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) != env.oldSerial || env.renewOps(t) != 0 {
		t.Fatal("renewal ran while restore was pending")
	}
}

func TestFR20RenewIssueFailureLeavesStoredSerial(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	env.issuer.fail = true
	if err := env.loop.Pass(context.Background()); err == nil {
		t.Fatal("issue failure was ignored")
	}
	if env.serial(t) != env.oldSerial {
		t.Fatal("stored serial changed after a failed issue")
	}
	env.issuer.fail = false
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) == env.oldSerial {
		t.Fatal("later pass did not renew")
	}
}

func TestFR28RenewDoesNotFailRunningJob(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	ctx := context.Background()
	if err := env.db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "RUNNING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := env.db.Queries().GetJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "RUNNING" {
		t.Fatalf("job %s", job.Status)
	}
}

func TestFR13RenewDoesNotTakeJobSlot(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	ctx := context.Background()
	if err := env.db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "RUNNING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := env.db.Queries().GetActiveJob(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if job.ID != "j" {
		t.Fatalf("active job %s", job.ID)
	}
}

func TestFR108RenewRefusesRepeatWithoutInspect(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	env.insertRenewOp(t, env.oldSerial)
	env.issuer.inspectFail = true
	before := env.issuer.issues
	if err := env.loop.renewSidecarCertificates(context.Background()); err == nil {
		t.Fatal("unreadable files were treated as a finished inspect")
	}
	if env.issuer.issues != before {
		t.Fatal("Issue ran without a successful inspect")
	}
}

type renewEnv struct {
	db        *store.DB
	loop      *Loop
	auth      *supervisor.Authority
	issuer    *authIssuer
	sidecar   *fakeSidecar
	oldSerial string
}

func newRenewEnv(t *testing.T, notAfter time.Time, desired, observed string) *renewEnv {
	t.Helper()
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if _, err := db.Queries().UpdateEnvironmentDesired(ctx, sqlcgen.UpdateEnvironmentDesiredParams{
		DesiredState: desired, ID: "e", DesiredRevision: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: observed, ID: "e",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	container, side := "c1", "s1"
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().SetSidecarContainer(ctx, sqlcgen.SetSidecarContainerParams{
		SidecarContainerID: &side, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	auth, err := supervisor.Open(t.TempDir(), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := auth.Issue("rt", 1)
	if err != nil {
		t.Fatal(err)
	}
	serial := issued.Serial
	until := notAfter.UTC().Format(time.RFC3339Nano)
	if err := db.Queries().SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
		SidecarCertSerial: &serial, SidecarCertNotAfter: &until, ID: "rt",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
		RuntimeInstanceID: "rt", SessionID: "sess", Epoch: 1, SupervisorInstanceID: "side", Connected: 1, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	issuer := &authIssuer{auth: auth}
	sideFake := &fakeSidecar{seen: Container{ID: side, Running: observed == "RUNNING", Role: roleSidecar}}
	runtime := &fakeRuntime{found: []Container{
		{ID: container, Running: observed == "RUNNING", Role: "workload"},
		{ID: side, Running: observed == "RUNNING", Role: roleSidecar},
	}}
	ids := 0
	loop := &Loop{
		DB: db, Runtime: runtime, Sidecars: sideFake, Issuer: issuer,
		Dial: func(context.Context, string) (Launcher, func(), error) {
			return &fakeLauncher{instance: "inst", inspect: AttemptView{Present: true, Phase: "RUNNING", GroupEmpty: true}}, func() {}, nil
		},
		Now: time.Now,
		NewID: func() string {
			ids++
			return "id-" + time.Now().Format("150405") + string(rune('a'+ids))
		},
		Policy: Policy{
			SidecarPath: "/aic-sidecar", SidecarImage: "debian:bookworm-slim",
			SidecarCPU: 100, SidecarMemory: 64 << 20, SidecarPids: 64, SidecarRedial: time.Second,
			SidecarCertRenewBefore: time.Hour,
			ControlEndpoint:        "127.0.0.1:7443", ControlNetwork: "aic-control",
			UID: 1, GID: 1, JobCancel: 10 * time.Second, RuntimeStop: 15 * time.Second, Verify: 5 * time.Second,
		},
	}
	return &renewEnv{db: db, loop: loop, auth: auth, issuer: issuer, sidecar: sideFake, oldSerial: serial}
}

func (e *renewEnv) serial(t *testing.T) string {
	t.Helper()
	runtime, err := e.db.Queries().GetRuntimeInstance(context.Background(), "rt")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.SidecarCertSerial == nil {
		return ""
	}
	return *runtime.SidecarCertSerial
}

func (e *renewEnv) renewOps(t *testing.T) int {
	t.Helper()
	n := 0
	for _, state := range []string{
		string(lifecycle.OpPending), string(lifecycle.OpExecuting), string(lifecycle.OpUncertain),
		string(lifecycle.OpSucceeded), string(lifecycle.OpFailed),
	} {
		ops, err := e.db.Queries().ListOperationsByState(context.Background(), state)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			if op.OperationType == opSidecarCertRenew {
				n++
			}
		}
	}
	return n
}

func (e *renewEnv) insertRenewOp(t *testing.T, serial string) {
	t.Helper()
	req := &apiv1.OperationRequest{
		OperationType: opSidecarCertRenew, TargetId: "rt", EnvironmentId: "e", ProjectId: "p",
		ExpectedGeneration: 1, SidecarCertSerial: serial,
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := Fingerprint(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Queries().InsertOperation(context.Background(), sqlcgen.InsertOperationParams{
		ID: "renew-1", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "sidecar-cert-renew:rt:" + serial,
		Fingerprint: fp, Payload: payload, State: string(lifecycle.OpExecuting),
		OperationType: opSidecarCertRenew, TargetID: "rt", Revision: 1, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
}

type authIssuer struct {
	auth          *supervisor.Authority
	issues        int
	fail          bool
	inspectFail   bool
	inspectFailID string
}

func (a *authIssuer) Issue(runtimeID string, generation int64) (CertMaterial, error) {
	a.issues++
	if a.fail {
		return CertMaterial{}, os.ErrPermission
	}
	issued, err := a.auth.Issue(runtimeID, generation)
	if err != nil {
		return CertMaterial{}, err
	}
	return CertMaterial{Serial: issued.Serial, NotBefore: issued.NotBefore, NotAfter: issued.NotAfter, Dir: issued.Dir}, nil
}

func (a *authIssuer) Inspect(runtimeID string, generation int64) (CertMaterial, error) {
	if a.inspectFail || (a.inspectFailID != "" && runtimeID == a.inspectFailID) {
		return CertMaterial{}, os.ErrPermission
	}
	issued, err := a.auth.InspectClient(runtimeID, generation)
	if err != nil {
		if os.IsPermission(err) {
			return CertMaterial{}, err
		}
		return CertMaterial{}, ErrPairUnusable
	}
	return CertMaterial{Serial: issued.Serial, NotBefore: issued.NotBefore, NotAfter: issued.NotAfter, Dir: issued.Dir}, nil
}

type envRuntime struct {
	fakeRuntime
	byEnv map[string][]Container
}

func (f *envRuntime) FindByLabels(_ context.Context, labels map[string]string) ([]Container, error) {
	return f.byEnv[labels[labelEnvironment]], nil
}

func (f *envRuntime) Inspect(_ context.Context, id string) (Container, error) {
	for _, containers := range f.byEnv {
		for _, item := range containers {
			if item.ID == id {
				return item, nil
			}
		}
	}
	return Container{}, ErrNotFound
}

type goneRuntime struct{ fakeRuntime }

func (goneRuntime) FindByLabels(context.Context, map[string]string) ([]Container, error) {
	return nil, nil
}
func (goneRuntime) Inspect(context.Context, string) (Container, error) {
	return Container{}, ErrNotFound
}
func (goneRuntime) Remove(context.Context, string) error { return nil }

func (a *authIssuer) Dir(runtimeID string) string { return a.auth.Dir(runtimeID) }
func (a *authIssuer) Remove(runtimeID string) error {
	return a.auth.Remove(runtimeID)
}

func TestFR20RenewFailureDoesNotStopOtherEnvironment(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "RUNNING")
	ctx := context.Background()
	image := "alpine:3"
	cpu, memory, pids := int64(100), int64(1024), int64(16)
	if err := env.db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e2", ProjectID: "p", WorkspaceID: "w", Name: "env2",
		DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.db.Queries().UpdateEnvironmentConfig(ctx, sqlcgen.UpdateEnvironmentConfigParams{
		DesiredImage: &image, DesiredCpuMillis: &cpu, DesiredMemoryBytes: &memory, DesiredPids: &pids,
		ID: "e2", DesiredRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt2", EnvironmentID: "e2", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	container, side := "c2", "s2"
	if err := env.db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: "rt2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Queries().SetSidecarContainer(ctx, sqlcgen.SetSidecarContainerParams{
		SidecarContainerID: &side, ID: "rt2",
	}); err != nil {
		t.Fatal(err)
	}
	issued, err := env.auth.Issue("rt2", 1)
	if err != nil {
		t.Fatal(err)
	}
	serial := issued.Serial
	until := time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339Nano)
	if err := env.db.Queries().SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
		SidecarCertSerial: &serial, SidecarCertNotAfter: &until, ID: "rt2",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Queries().InsertSupervisorSession(ctx, sqlcgen.InsertSupervisorSessionParams{
		RuntimeInstanceID: "rt2", SessionID: "sess2", Epoch: 1, SupervisorInstanceID: "side2", Connected: 1, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	env.issuer.inspectFailID = "rt"
	env.loop.Runtime = &envRuntime{byEnv: map[string][]Container{
		"e": {
			{ID: "c1", Running: true, Role: "workload"},
			{ID: "s1", Running: true, Role: roleSidecar},
		},
		"e2": {
			{ID: "c2", Running: true, Role: "workload"},
			{ID: "s2", Running: false, Role: roleSidecar},
		},
	}}
	env.sidecar.seen = Container{ID: "s2", Running: false, Role: roleSidecar}
	if err := env.loop.Pass(ctx); err == nil {
		t.Fatal("failed renewal was not reported")
	}
	runtime, err := env.db.Queries().GetRuntimeInstance(ctx, "rt2")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.SidecarCertSerial == nil || *runtime.SidecarCertSerial == serial {
		t.Fatal("environment B did not renew in the same pass")
	}
	sess, err := env.db.Queries().GetSupervisorSession(ctx, "rt2")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Connected == 1 {
		t.Fatal("environment B did not converge after the other renewal failed")
	}
}

func TestFR20DeleteClosesUnfinishedRenewal(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "DELETED", "STOPPED")
	env.loop.Runtime = &goneRuntime{}
	env.sidecar.seen = Container{ID: "s1", Running: false, Role: roleSidecar}
	env.insertRenewOp(t, env.oldSerial)
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertNoOpenRenewal(t, env)
}

func TestFR20RecreateClosesUnfinishedRenewal(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "STOPPED")
	env.loop.Runtime = &goneRuntime{}
	env.sidecar.seen = Container{ID: "s1", Running: false, Role: roleSidecar}
	env.insertRenewOp(t, env.oldSerial)
	if err := env.db.Queries().InsertOperation(context.Background(), sqlcgen.InsertOperationParams{
		ID: "recreate", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "recreate",
		Fingerprint: []byte{1}, Payload: []byte{1}, State: string(lifecycle.OpExecuting),
		OperationType: "RECREATE", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertNoOpenRenewal(t, env)
	if env.issuer.issues != 0 {
		t.Fatal("recreate finished the abandoned renewal by issuing again")
	}
}

func TestFR20UnknownEnvironmentIsNotRenewed(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(30*time.Minute), "RUNNING", "UNKNOWN")
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.serial(t) != env.oldSerial || env.issuer.issues != 0 {
		t.Fatal("UNKNOWN environment was renewed")
	}
}

func TestFR20RemovedRuntimeIsNotRenewed(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(-time.Minute), "RUNNING", "ABSENT")
	if err := env.issuer.Remove("rt"); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues != 0 {
		t.Fatal("removed runtime was issued a new certificate")
	}
	if _, err := env.auth.InspectClient("rt", 1); err == nil {
		t.Fatal("removed runtime certificate directory was recreated")
	}
}

func TestFR20RemovalWindowDoesNotRecreateCertDir(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(-time.Minute), "DELETED", "STOPPED")
	env.loop.Runtime = &goneRuntime{}
	env.sidecar.seen = Container{ID: "s1", Running: false, Role: roleSidecar}
	if err := env.issuer.Remove("rt"); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues != 0 {
		t.Fatal("runtime being removed was issued a new certificate")
	}
}

func TestFR20RecreateDoesNotRenewOldRuntime(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(-time.Minute), "RUNNING", "STOPPED")
	if err := env.db.Queries().InsertOperation(context.Background(), sqlcgen.InsertOperationParams{
		ID: "recreate", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "recreate",
		Fingerprint: []byte{1}, Payload: []byte{1}, State: string(lifecycle.OpExecuting),
		OperationType: "RECREATE", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	env.loop.Runtime = &goneRuntime{}
	env.sidecar.seen = Container{ID: "s1", Running: false, Role: roleSidecar}
	if err := env.issuer.Remove("rt"); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues != 0 {
		t.Fatal("recreate renewed the runtime being removed")
	}
}

func TestFR65RestoredAbsentRuntimeIsNotRenewed(t *testing.T) {
	env := newRenewEnv(t, time.Now().Add(-time.Minute), "STOPPED", "ABSENT")
	if err := env.issuer.Remove("rt"); err != nil {
		t.Fatal(err)
	}
	if err := env.loop.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if env.issuer.issues != 0 {
		t.Fatal("restored retired runtime was issued a certificate")
	}
}

func assertNoOpenRenewal(t *testing.T, env *renewEnv) {
	t.Helper()
	for _, state := range []string{string(lifecycle.OpPending), string(lifecycle.OpExecuting), string(lifecycle.OpUncertain)} {
		ops, err := env.db.Queries().ListOperationsByState(context.Background(), state)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			if op.OperationType == opSidecarCertRenew {
				t.Fatalf("renewal %s still %s", op.ID, op.State)
			}
		}
	}
}
