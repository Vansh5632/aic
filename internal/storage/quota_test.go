package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

type fakeQuota struct {
	limits     map[uint32]QuotaLimit
	dirs       []string
	clearErr   error
	mismatch   bool
	inherits   bool
	inheritID  uint32
	inheritErr error
}

func (f *fakeQuota) SetProject(dir string, projid uint32, limit QuotaLimit) error {
	if f.limits == nil {
		f.limits = map[uint32]QuotaLimit{}
	}
	f.dirs = append(f.dirs, dir)
	f.limits[projid] = limit
	return nil
}

func (f *fakeQuota) RootInheritsProject(string) (uint32, bool, error) {
	if f.inheritErr != nil {
		return 0, false, f.inheritErr
	}
	return f.inheritID, f.inherits, nil
}

func (f *fakeQuota) GetProject(dir string, projid uint32) (QuotaLimit, error) {
	got := f.limits[projid]
	if f.mismatch {
		got.Bytes++
	}
	return got, nil
}

func (f *fakeQuota) ClearProject(dir string, projid uint32) error {
	if f.clearErr != nil {
		return f.clearErr
	}
	if f.limits == nil {
		f.limits = map[uint32]QuotaLimit{}
	}
	f.limits[projid] = QuotaLimit{}
	return nil
}

type gateAdmission struct{ admitted bool }

func (g *gateAdmission) EnqueueStorage(context.Context, string, string, string, string, int64, int64) error {
	return nil
}

func (g *gateAdmission) Schedule(context.Context) error { return nil }

func (g *gateAdmission) StorageAdmitted(context.Context, string) (bool, error) {
	return g.admitted, nil
}

func TestFR98QuotaReadbackBeforeReady(t *testing.T) {
	svc, ctx := readyService(t)
	quota := &fakeQuota{}
	svc.Quotas = quota
	row, err := svc.CreateResource(ctx, "quota", "p", KindData, "", "", 4096, 10)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != string(ResReady) {
		t.Fatalf("state %s", row.State)
	}
	if row.XfsProjid == nil || *row.XfsProjid != 1 {
		t.Fatalf("projid %v", row.XfsProjid)
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if open.State != string(lifecycle.AllocActive) || open.ByteQuota != 4096 || open.InodeQuota != 10 {
		t.Fatalf("reservation %+v", open)
	}
	if quota.limits[1] != (QuotaLimit{Bytes: 4096, Inodes: 10}) {
		t.Fatalf("applied %+v", quota.limits[1])
	}
}

func TestAfterQuotaSetBeforeReadySkipsReady(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{}
	t.Setenv("AIC_FAILPOINT", "after_quota_set_before_ready")
	if _, err := svc.CreateResource(ctx, "crash", "p", KindData, "", "", 4096, 10); !errors.Is(err, journal.ErrCrashed) {
		t.Fatal(err)
	}
	rows := mustResources(t, ctx, svc)
	if len(rows) != 1 || rows[0].State == string(ResReady) {
		t.Fatalf("resource %+v", rows)
	}
	if _, err := svc.DB.Queries().GetOpenStorageReservation(ctx, rows[0].ID); err == nil {
		t.Fatal("reservation committed before the failpoint")
	}
	t.Setenv("AIC_FAILPOINT", "")
	if err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	ready := mustResources(t, ctx, svc)[0]
	if ready.State != string(ResReady) {
		t.Fatalf("state %s", ready.State)
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, ready.ID)
	if err != nil || open.State != string(lifecycle.AllocActive) {
		t.Fatalf("reservation %+v %v", open, err)
	}
}

func TestFR98ProjidIsNotReused(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{}
	first := mustQuota(t, svc, "one")
	second := mustQuota(t, svc, "two")
	if _, err := svc.DeleteResource(ctx, "drop", "p", first.ID, first.Generation, false); err != nil {
		t.Fatal(err)
	}
	third := mustQuota(t, svc, "three")
	if *first.XfsProjid != 1 || *second.XfsProjid != 2 || *third.XfsProjid != 3 {
		t.Fatalf("projids %d %d %d", *first.XfsProjid, *second.XfsProjid, *third.XfsProjid)
	}
}

func TestFR98QuotaMismatchDoesNotMarkReady(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{mismatch: true}
	if _, err := svc.CreateResource(ctx, "bad", "p", KindData, "", "", 4096, 10); err == nil {
		t.Fatal("mismatch marked ready")
	}
	row := mustResources(t, ctx, svc)[0]
	if row.State == string(ResReady) {
		t.Fatal("ready after a mismatched readback")
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err != nil || open.State != string(lifecycle.AllocReconciling) {
		t.Fatalf("reservation %+v %v", open, err)
	}
}

func TestFR98AmbiguousClearStaysBlocked(t *testing.T) {
	svc, ctx := readyService(t)
	quota := &fakeQuota{clearErr: errors.New("ambiguous")}
	svc.Quotas = quota
	row := mustQuota(t, svc, "held")
	if _, err := svc.DeleteResource(ctx, "drop", "p", row.ID, row.Generation, false); err == nil {
		t.Fatal("ambiguous clear purged the resource")
	}
	again, err := svc.DB.Queries().GetStorageResource(ctx, row.ID)
	if err != nil || again.State == string(ResPurged) {
		t.Fatalf("state %+v %v", again.State, err)
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err != nil || open.State != string(lifecycle.AllocBlocked) {
		t.Fatalf("reservation %+v %v", open, err)
	}
}

func TestFR98VerifiedClearReleasesAfterPurge(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{}
	row := mustQuota(t, svc, "gone")
	purged, err := svc.DeleteResource(ctx, "drop", "p", row.ID, row.Generation, false)
	if err != nil {
		t.Fatal(err)
	}
	if purged.State != string(ResPurged) {
		t.Fatalf("state %s", purged.State)
	}
	if _, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID); err == nil {
		t.Fatal("released reservation is still charged")
	}
	var state string
	if err := svc.DB.SQL.QueryRowContext(ctx, `SELECT state FROM storage_quota_reservations WHERE resource_id = ?`, row.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != string(lifecycle.AllocReleased) {
		t.Fatalf("state %s", state)
	}
}

func TestFR98ReconcileMovesAMismatchedReservation(t *testing.T) {
	svc, ctx := readyService(t)
	quota := &fakeQuota{}
	svc.Quotas = quota
	row := mustQuota(t, svc, "drift")
	quota.limits[uint32(*row.XfsProjid)] = QuotaLimit{Bytes: 1, Inodes: 1}
	if err := svc.ReconcileQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err != nil || open.State != string(lifecycle.AllocReconciling) {
		t.Fatalf("reservation %+v %v", open, err)
	}
}

func TestStorageQueueWaitsBeforeReady(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{}
	svc.Admission = &gateAdmission{}
	if _, err := svc.CreateResource(ctx, "wait", "p", KindData, "", "", 4096, 10); err == nil {
		t.Fatal("waiting request became ready")
	}
	if mustResources(t, ctx, svc)[0].State == string(ResReady) {
		t.Fatal("ready while the storage request is waiting")
	}
}

// projidAdmission refuses to admit a storage request until the resource row
// already stores a positive XFS project id, matching reserveStorage.
type projidAdmission struct {
	db         *store.DB
	sawMissing bool
	sawPresent bool
	admitted   bool
}

func (g *projidAdmission) EnqueueStorage(context.Context, string, string, string, string, int64, int64) error {
	return nil
}

func (g *projidAdmission) Schedule(ctx context.Context) error {
	rows, err := g.db.Queries().ListStorageResourcesByProject(ctx, "p")
	if err != nil {
		return err
	}
	if len(rows) == 0 || rows[0].XfsProjid == nil || *rows[0].XfsProjid <= 0 {
		g.sawMissing = true
		g.admitted = false
		return nil
	}
	g.sawPresent = true
	g.admitted = true
	return nil
}

func (g *projidAdmission) StorageAdmitted(context.Context, string) (bool, error) {
	return g.admitted, nil
}

// oracle:fr98-projid-before-storage-admit
func TestFR98QuotaCreateAssignsProjectIdBeforeAdmission(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = XFSQuota{}
	gate := &projidAdmission{db: svc.DB}
	svc.Admission = gate
	_, err := svc.CreateResource(ctx, "first-quota", "p", KindData, "", "", 4096, 10)
	row := mustResources(t, ctx, svc)[0]
	if gate.sawMissing || !gate.sawPresent {
		t.Fatalf("admission scheduled before project id: missing=%v present=%v projid=%v err=%v", gate.sawMissing, gate.sawPresent, row.XfsProjid, err)
	}
	if row.XfsProjid == nil || *row.XfsProjid <= 0 {
		t.Fatalf("project id %v", row.XfsProjid)
	}
	if err != nil && strings.Contains(err.Error(), "storage request is waiting") {
		t.Fatalf("first quota create stayed waiting: %v", err)
	}
}

func TestFR98QuotaWaitDoesNotPublishBeforeAdmission(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = XFSQuota{}
	svc.Admission = &gateAdmission{}
	if _, err := svc.CreateResource(ctx, "wait-xfs", "p", KindData, "", "", 4096, 10); err == nil {
		t.Fatal("waiting request became ready")
	}
	row := mustResources(t, ctx, svc)[0]
	if row.State == string(ResReady) {
		t.Fatal("ready while the storage request is waiting")
	}
	if _, err := os.Stat(filepath.Join(svc.Config.Root, "resources", row.ID)); !os.IsNotExist(err) {
		t.Fatalf("published before admission: %v", err)
	}
}

func mustQuota(t *testing.T, svc *Service, key string) sqlcgen.StorageResource {
	t.Helper()
	row, err := svc.CreateResource(context.Background(), key, "p", KindData, "", "", 4096, 10)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// chargeAdmission records a RESERVED storage quota reservation the way
// admission.reserveStorage does, so a fake QuotaControl can exercise the
// pre-publication path that the XFSQuota type assertion currently skips.
type chargeAdmission struct {
	db          *store.DB
	resourceID  string
	operationID string
	projectID   string
	bytes       int64
	inodes      int64
	admitted    bool
}

func (c *chargeAdmission) EnqueueStorage(_ context.Context, projectID, resourceID, operationID, _ string, bytes, inodes int64) error {
	c.projectID, c.resourceID, c.operationID = projectID, resourceID, operationID
	c.bytes, c.inodes = bytes, inodes
	return nil
}

func (c *chargeAdmission) Schedule(ctx context.Context) error {
	row, err := c.db.Queries().GetStorageResource(ctx, c.resourceID)
	if err != nil {
		return err
	}
	if row.XfsProjid == nil || *row.XfsProjid <= 0 {
		c.admitted = false
		return nil
	}
	_, err = c.db.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err == nil {
		c.admitted = true
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := c.db.Queries().InsertStorageReservation(ctx, sqlcgen.InsertStorageReservationParams{
		ID: "resv-" + row.ID, ResourceID: row.ID, ProjectID: c.projectID, XfsProjid: *row.XfsProjid,
		ByteQuota: c.bytes, InodeQuota: c.inodes, State: string(lifecycle.AllocReserved),
		OperationID: c.operationID, PolicyGeneration: 1, CreatedAt: "t",
	}); err != nil {
		return err
	}
	c.admitted = true
	return nil
}

func (c *chargeAdmission) StorageAdmitted(context.Context, string) (bool, error) {
	return c.admitted, nil
}

func TestFR98QuotaLimitIsSetBeforeFill(t *testing.T) {
	svc, ctx := readyService(t)
	quota := &fakeQuota{}
	svc.Quotas = quota
	src := filepath.Join(svc.Config.ImportRoot, "tree")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateResource(ctx, "limit-before-fill", "p", KindSource, src, "", 4096, 10); err != nil {
		t.Fatal(err)
	}
	if len(quota.dirs) == 0 || !strings.Contains(quota.dirs[0], string(filepath.Separator)+"staging"+string(filepath.Separator)) {
		t.Fatalf("first quota set dirs %v, want the staging directory before the fill", quota.dirs)
	}
}

func TestFR98QuotaCreateRefusesInheritedStorageRoot(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{inherits: true, inheritID: 78}
	_, err := svc.CreateResource(ctx, "inherit", "p", KindData, "", "", 4096, 10)
	if err == nil {
		t.Fatal("quota create succeeded on a storage root that inherits a project id")
	}
	if !strings.Contains(err.Error(), "inherits") || !strings.Contains(err.Error(), "78") {
		t.Fatalf("refusal %v, want a message naming the inherited project id", err)
	}
	if _, statErr := os.Stat(filepath.Join(svc.Config.Root, "resources")); statErr != nil {
		t.Fatal(statErr)
	}
	entries, err := os.ReadDir(filepath.Join(svc.Config.Root, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging leftover %v", entries)
	}
}

func TestFR98DefinitiveCreateFailureReleasesQuotaAndAdmission(t *testing.T) {
	svc, ctx := readyService(t)
	quota := &fakeQuota{}
	svc.Quotas = quota
	admit := &chargeAdmission{db: svc.DB}
	svc.Admission = admit
	if _, err := svc.CreateResource(ctx, "fail-import", "p", KindSource, "/etc", "", 4096, 10); err == nil {
		t.Fatal("import outside the import root succeeded")
	}
	if !admit.admitted {
		t.Fatal("quota create failed before the storage reservation was charged")
	}
	row := mustResources(t, ctx, svc)[0]
	if row.State != string(ResProvisionFailed) {
		t.Fatalf("state %s", row.State)
	}
	if _, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID); err == nil {
		t.Fatal("failed create left the storage reservation charged")
	}
	var state string
	if err := svc.DB.SQL.QueryRowContext(ctx, `SELECT state FROM storage_quota_reservations WHERE resource_id = ?`, row.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != string(lifecycle.AllocReleased) {
		t.Fatalf("reservation state %s", state)
	}
	if row.XfsProjid == nil {
		t.Fatal("failed create stored no project id")
	}
	if quota.limits[uint32(*row.XfsProjid)] != (QuotaLimit{}) {
		t.Fatalf("failed create left quota %+v", quota.limits[uint32(*row.XfsProjid)])
	}
	entries, err := os.ReadDir(filepath.Join(svc.Config.Root, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging leftover %v", entries)
	}
}

func TestFR98CreateReconcilesAfterPublishWithReservedQuota(t *testing.T) {
	svc, ctx := readyService(t)
	svc.Quotas = &fakeQuota{}
	svc.Admission = &chargeAdmission{db: svc.DB}
	t.Setenv("AIC_FAILPOINT", "after_staging_publish")
	if _, err := svc.CreateResource(ctx, "crash-publish", "p", KindData, "", "", 4096, 10); !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("create err %v", err)
	}
	row := mustResources(t, ctx, svc)[0]
	if row.State == string(ResReady) {
		t.Fatal("ready after the publish failpoint")
	}
	open, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if open.State != string(lifecycle.AllocReserved) && open.State != string(lifecycle.AllocActive) {
		t.Fatalf("reservation %+v", open)
	}
	t.Setenv("AIC_FAILPOINT", "")
	if err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	ready := mustResources(t, ctx, svc)[0]
	if ready.State != string(ResReady) {
		t.Fatalf("state %s", ready.State)
	}
	open, err = svc.DB.Queries().GetOpenStorageReservation(ctx, ready.ID)
	if err != nil || open.State != string(lifecycle.AllocActive) {
		t.Fatalf("reservation %+v %v", open, err)
	}
}

// A tree that is still on disk keeps its charge. The retry after a publish
// crash is refused here, and that refusal must not release the quota.
func TestFR98FailedCreateKeepsTheChargeWhileFilesRemain(t *testing.T) {
	svc, ctx := readyService(t)
	quota := &fakeQuota{}
	svc.Quotas = quota
	svc.Admission = &chargeAdmission{db: svc.DB}
	t.Setenv("AIC_FAILPOINT", "after_staging_publish")
	if _, err := svc.CreateResource(ctx, "crash-publish", "p", KindData, "", "", 4096, 10); !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("create err %v", err)
	}
	t.Setenv("AIC_FAILPOINT", "")
	quota.inherits, quota.inheritID = true, 78
	_ = svc.Reconcile(ctx)

	row := mustResources(t, ctx, svc)[0]
	if _, err := os.Stat(filepath.Join(svc.Config.Root, "resources", row.ID)); err != nil {
		t.Fatal(err)
	}
	if row.State == string(ResProvisionFailed) {
		t.Fatal("a published tree was recorded as PROVISION_FAILED")
	}
	if _, err := svc.DB.Queries().GetOpenStorageReservation(ctx, row.ID); err != nil {
		t.Fatalf("the charge was released while files remain: %v", err)
	}
	if quota.limits[uint32(*row.XfsProjid)] == (QuotaLimit{}) {
		t.Fatal("the quota was cleared while files remain")
	}

	quota.inherits = false
	if err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mustResources(t, ctx, svc)[0]; got.State != string(ResReady) {
		t.Fatalf("state %s after the root was corrected", got.State)
	}
}
