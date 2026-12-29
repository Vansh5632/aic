package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	launcherv1 "github.com/vansh5632/aic/gen/go/launcher/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/launcherclient"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestFR12ReadLogUsesAttemptRuntimeGeneration(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertRuntime(t, "rt2", 2, "cid-new")
	fx.insertAttempt(t, ptr(int64(1)))
	rt := fx.runtime(t)
	rt.InspectFn = func(_ context.Context, id string) (journal.Container, error) {
		fx.inspected = append(fx.inspected, id)
		return journal.Container{ID: id, Running: false}, nil
	}
	fx.logs.copyFn = func(_ context.Context, id, attemptID string, _ int64) ([]byte, error) {
		fx.copied = append(fx.copied, id)
		if id != "cid-old" || attemptID != "att1" {
			t.Fatalf("copied %s %s", id, attemptID)
		}
		return []byte("hello-m3"), nil
	}
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.GetData()) != "hello-m3" {
		t.Fatalf("data %q", resp.GetData())
	}
	if len(fx.copied) != 1 || fx.copied[0] != "cid-old" {
		t.Fatalf("copied %#v", fx.copied)
	}
	for _, id := range fx.inspected {
		if id == "cid-new" {
			t.Fatal("latest runtime was inspected")
		}
	}
}

func TestFR12ReadLogRefusesNullRuntimeGeneration(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, nil)
	_, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "attempt has no runtime generation" {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ReadLogStoppedContainerReturnsFileBytes(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = stopped("cid-old")
	fx.logs.body = []byte("hello-m3")
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.GetData()) != "hello-m3" || !resp.GetComplete() || resp.GetTruncated() {
		t.Fatalf("%+v", resp)
	}
}

func TestFR08ReadLogRemovedContainerIsGone(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = func(context.Context, string) (journal.Container, error) {
		return journal.Container{}, journal.ErrNotFound
	}
	_, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if status.Code(err) != codes.NotFound || status.Convert(err).Message() != "log no longer available" {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ReadLogMissingFileIsGone(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = stopped("cid-old")
	fx.logs.err = journal.ErrNotFound
	_, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if status.Code(err) != codes.NotFound || status.Convert(err).Message() != "log no longer available" {
		t.Fatalf("got %v", err)
	}
}

func TestFR12ReadLogRefusedArchiveIsNotGone(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = stopped("cid-old")
	fx.logs.err = ErrLogArchiveRefused
	_, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "log archive refused" {
		t.Fatalf("got %v", err)
	}
}

func TestFR18ReadLogStoppedDoesNotClaimDurability(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = stopped("cid-old")
	fx.logs.body = []byte("hello-m3")
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.GetData()) != "hello-m3" {
		t.Fatalf("data %q", resp.GetData())
	}
}

func TestFR12ReadLogStopBetweenInspectAndLiveRead(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	n := 0
	fx.runtime(t).InspectFn = func(_ context.Context, id string) (journal.Container, error) {
		n++
		if n == 1 {
			return journal.Container{ID: id, Running: true}, nil
		}
		return journal.Container{ID: id, Running: false}, nil
	}
	fx.dialErr = errors.New("container stopped")
	fx.logs.body = []byte("hello-m3")
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.GetData()) != "hello-m3" {
		t.Fatalf("data %q", resp.GetData())
	}
}

func TestFR12ReadLogUnknownAttemptFallsBackToArchive(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = func(_ context.Context, id string) (journal.Container, error) {
		return journal.Container{ID: id, Running: true}, nil
	}
	fx.launcher.readErr = &launcherclient.StatusError{Code: launcherv1.ErrorCode_ERROR_CODE_UNKNOWN_ATTEMPT, Message: "attempt is not known to this launcher"}
	fx.logs.body = []byte("old-log")
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.GetData()) != "old-log" {
		t.Fatalf("data %q", resp.GetData())
	}
}

func TestFR12ReadLogDoesNotSearchLatestRuntimeAfterRecreate(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertRuntime(t, "rt2", 2, "cid-new")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = func(_ context.Context, id string) (journal.Container, error) {
		fx.inspected = append(fx.inspected, id)
		if id == "cid-old" {
			return journal.Container{}, journal.ErrNotFound
		}
		return journal.Container{ID: id, Running: true}, nil
	}
	fx.logs.copyFn = func(_ context.Context, id, _ string, _ int64) ([]byte, error) {
		fx.copied = append(fx.copied, id)
		return []byte("should-not-read"), nil
	}
	_, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if status.Code(err) != codes.NotFound || status.Convert(err).Message() != "log no longer available" {
		t.Fatalf("got %v", err)
	}
	for _, id := range append(fx.inspected, fx.copied...) {
		if id == "cid-new" {
			t.Fatal("successor container was searched")
		}
	}
}

func TestFR12ReadLogLivePathUnchanged(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = func(_ context.Context, id string) (journal.Container, error) {
		return journal.Container{ID: id, Running: true}, nil
	}
	fx.launcher.data = []byte("live-bytes")
	fx.launcher.complete = true
	fx.logs.copyFn = func(context.Context, string, string, int64) ([]byte, error) {
		t.Fatal("archive read ran while the launcher answered")
		return nil, nil
	}
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", Offset: 0, MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.GetData()) != "live-bytes" || !resp.GetComplete() {
		t.Fatalf("%+v", resp)
	}
}

func TestFR12ReadLogExactSizeStoppedIsTruncated(t *testing.T) {
	fx := newLogFixture(t)
	fx.insertRuntime(t, "rt1", 1, "cid-old")
	fx.insertAttempt(t, ptr(int64(1)))
	fx.runtime(t).InspectFn = stopped("cid-old")
	fx.logs.body = bytesOf('a', 32)
	resp, err := fx.api.ReadLog(context.Background(), &apiv1.ReadLogRequest{JobId: "job1", MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.GetTruncated() || !resp.GetComplete() {
		t.Fatalf("%+v", resp)
	}
}

type logFixture struct {
	api       *RuntimeAPI
	svc       *admission.Service
	runtimeSt *logRuntime
	logs      *logCopier
	launcher  *logLauncher
	dialErr   error
	inspected []string
	copied    []string
}

func newLogFixture(t *testing.T) *logFixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), apiMigrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := admission.New(db)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "web",
		DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	logMax := int64(32)
	if err := q.InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "job1", EnvironmentID: "e", ProjectID: "p", Status: "SUCCEEDED", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetJobLaunch(ctx, sqlcgen.SetJobLaunchParams{LogMaxBytes: &logMax, ID: "job1"}); err != nil {
		t.Fatal(err)
	}
	fx := &logFixture{svc: svc, logs: &logCopier{}, launcher: &logLauncher{}}
	fx.runtimeSt = &logRuntime{}
	fx.api = &RuntimeAPI{
		Admission: svc,
		Logs:      fx.logs,
		Loop: &journal.Loop{
			DB:      db,
			Runtime: fx.runtimeSt,
			Dial: func(context.Context, string) (journal.Launcher, func(), error) {
				if fx.dialErr != nil {
					return nil, nil, fx.dialErr
				}
				return fx.launcher, func() {}, nil
			},
		},
	}
	return fx
}

func (fx *logFixture) insertRuntime(t *testing.T, id string, gen int64, container string) {
	t.Helper()
	ctx := context.Background()
	q := fx.svc.DB.Queries()
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: id, EnvironmentID: "e", ProjectID: "p", Generation: gen, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &container, ID: id,
	}); err != nil {
		t.Fatal(err)
	}
}

func (fx *logFixture) insertAttempt(t *testing.T, gen *int64) {
	t.Helper()
	if err := fx.svc.DB.Queries().InsertAttempt(context.Background(), sqlcgen.InsertAttemptParams{
		ID: "att1", JobID: "job1", EnvironmentID: "e", ProjectID: "p", RuntimeGeneration: gen, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func (fx *logFixture) runtime(t *testing.T) *logRuntime {
	t.Helper()
	return fx.runtimeSt
}

func stopped(id string) func(context.Context, string) (journal.Container, error) {
	return func(context.Context, string) (journal.Container, error) {
		return journal.Container{ID: id, Running: false}, nil
	}
}

func ptr[T any](v T) *T { return &v }

func bytesOf(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

func apiMigrationsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, "migrations")
		if _, err := os.Stat(filepath.Join(candidate, "001_lifecycle.sql")); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations not found")
		}
		dir = parent
	}
}

type logCopier struct {
	body   []byte
	err    error
	copyFn func(context.Context, string, string, int64) ([]byte, error)
}

func (c *logCopier) CopyAttemptLog(ctx context.Context, containerID, attemptID string, logMaxBytes int64) ([]byte, error) {
	if c.copyFn != nil {
		return c.copyFn(ctx, containerID, attemptID, logMaxBytes)
	}
	if c.err != nil {
		return nil, c.err
	}
	return append([]byte(nil), c.body...), nil
}

type logRuntime struct {
	InspectFn func(context.Context, string) (journal.Container, error)
}

func (f *logRuntime) ImageID(context.Context, string) (string, error) { return "", nil }
func (f *logRuntime) Create(context.Context, journal.RuntimeSpec) (string, error) {
	return "", nil
}
func (f *logRuntime) Start(context.Context, string) error { return nil }
func (f *logRuntime) Stop(context.Context, string, int) error {
	return nil
}
func (f *logRuntime) FindByLabels(context.Context, map[string]string) ([]journal.Container, error) {
	return nil, nil
}
func (f *logRuntime) Remove(context.Context, string) error { return nil }
func (f *logRuntime) Inspect(ctx context.Context, id string) (journal.Container, error) {
	if f.InspectFn != nil {
		return f.InspectFn(ctx, id)
	}
	return journal.Container{}, journal.ErrNotFound
}
func (f *logRuntime) InspectMounts(context.Context, string) (journal.MountInspection, error) {
	return journal.MountInspection{}, nil
}
func (f *logRuntime) InspectResolver(context.Context, string) (journal.ResolverInspection, error) {
	return journal.ResolverInspection{}, nil
}

type logLauncher struct {
	data     []byte
	complete bool
	readErr  error
}

func (l *logLauncher) Hello(context.Context, uint64) (string, error) { return "inst", nil }
func (l *logLauncher) InstanceID() string                            { return "inst" }
func (l *logLauncher) Inspect(context.Context, string, string) (journal.AttemptView, error) {
	return journal.AttemptView{}, nil
}
func (l *logLauncher) Launch(context.Context, string, journal.Command) (journal.AttemptView, error) {
	return journal.AttemptView{}, nil
}
func (l *logLauncher) Cancel(context.Context, string, string, uint64) (journal.AttemptView, error) {
	return journal.AttemptView{}, nil
}
func (l *logLauncher) ReadLog(context.Context, string, string, uint64, uint64) ([]byte, uint64, bool, bool, error) {
	if l.readErr != nil {
		return nil, 0, false, false, l.readErr
	}
	return append([]byte(nil), l.data...), uint64(len(l.data)), l.complete, false, nil
}

func TestFR12SliceArchiveLogHonorsOffsetAndComplete(t *testing.T) {
	window, next, complete, truncated, err := sliceArchiveLog([]byte("abcdefghij"), 4, 100, 32)
	if err != nil {
		t.Fatal(err)
	}
	if string(window) != "efghij" || next != 10 || !complete || truncated {
		t.Fatalf("window %q next %d complete %v truncated %v", window, next, complete, truncated)
	}
}

func TestFR12SliceArchiveLogIncompleteWindow(t *testing.T) {
	window, next, complete, truncated, err := sliceArchiveLog([]byte("abcdefghij"), 0, 3, 32)
	if err != nil {
		t.Fatal(err)
	}
	if string(window) != "abc" || next != 3 || complete || truncated {
		t.Fatalf("window %q next %d complete %v truncated %v", window, next, complete, truncated)
	}
}

func TestFR12SliceArchiveLogExactSizeIsTruncated(t *testing.T) {
	_, _, _, truncated, err := sliceArchiveLog(bytes.Repeat([]byte("a"), 32), 0, 64, 32)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("exact-size log was not reported truncated")
	}
}

func TestFR12SliceArchiveLogBelowLimitIsNotTruncated(t *testing.T) {
	_, _, _, truncated, err := sliceArchiveLog(bytes.Repeat([]byte("a"), 31), 0, 64, 32)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("short log was reported truncated")
	}
}

func TestFR12SliceArchiveLogOffsetPastEnd(t *testing.T) {
	window, next, complete, truncated, err := sliceArchiveLog([]byte("abcd"), 9, 8, 32)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 0 || next != 9 || complete || truncated {
		t.Fatalf("window %q next %d complete %v truncated %v", window, next, complete, truncated)
	}
}

func TestFR12SliceArchiveLogRejectsZeroMaxBytes(t *testing.T) {
	_, _, _, _, err := sliceArchiveLog([]byte("abcd"), 0, 0, 32)
	if err == nil {
		t.Fatal("zero max_bytes accepted")
	}
}

func TestFR12SliceArchiveLogCapsAtFrameLimit(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 1<<20)
	window, next, complete, _, err := sliceArchiveLog(data, 0, 1<<30, 1<<21)
	if err != nil {
		t.Fatal(err)
	}
	if len(window) != 1048576-256 || next != 1048576-256 || complete {
		t.Fatalf("window %d next %d complete %v", len(window), next, complete)
	}
}

// aic job logs -f stops only on complete, so a reader at the end must see it.
func TestFR12SliceArchiveLogIsCompleteAtTheEnd(t *testing.T) {
	for _, tc := range []struct {
		data   string
		offset uint64
	}{{"", 0}, {"abcd", 4}} {
		window, next, complete, _, err := sliceArchiveLog([]byte(tc.data), tc.offset, 8, 32)
		if err != nil {
			t.Fatal(err)
		}
		if len(window) != 0 || next != tc.offset || !complete {
			t.Fatalf("log %q offset %d: window %q next %d complete %v", tc.data, tc.offset, window, next, complete)
		}
	}
}
