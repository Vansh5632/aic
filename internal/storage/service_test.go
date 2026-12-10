package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"golang.org/x/sys/unix"
)

func TestFR33ResourceRowAndProjectAreImmutable(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	if _, err := svc.DB.SQL.ExecContext(ctx, `DELETE FROM storage_resources WHERE id = ?`, row.ID); err == nil {
		t.Fatal("deleted a storage resource")
	}
	if _, err := svc.DB.SQL.ExecContext(ctx, `UPDATE storage_resources SET project_id = 'other' WHERE id = ?`, row.ID); err == nil {
		t.Fatal("changed the owning project")
	}
}

func TestFR34CrossProjectBindingIsRejected(t *testing.T) {
	svc, ctx := readyService(t)
	if err := svc.DB.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p2", WorkspaceID: "w", Name: "other", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e2", ProjectID: "p2", WorkspaceID: "w", Name: "other", DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	row := mustCreateData(t, ctx, svc, "k")
	if _, err := svc.Bind(ctx, "b", "p", "e2", row.ID, "/data", ModeReadOnly, row.Generation); err == nil {
		t.Fatal("bound a resource to another project's environment")
	}
}

func TestFR36MixedBindingsCannotBothCommit(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	mustEnv(t, ctx, svc, "e2", "second")
	var wg sync.WaitGroup
	wg.Add(2)
	errs := make(chan error, 2)
	go func() {
		defer wg.Done()
		_, err := svc.Bind(ctx, "ro", "p", "e", row.ID, "/data", ModeReadOnly, row.Generation)
		errs <- err
	}()
	go func() {
		defer wg.Done()
		_, err := svc.Bind(ctx, "rw", "p", "e2", row.ID, "/data", ModeExclusive, row.Generation)
		errs <- err
	}()
	wg.Wait()
	close(errs)
	var failed int
	for err := range errs {
		if err != nil {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("mixed bindings failed %d times, want 1", failed)
	}
}

func TestFR40UnbindKeepsTheReservation(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	binding, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/data", ModeReadOnly, row.Generation)
	if err != nil {
		t.Fatal(err)
	}
	revoking, err := svc.Unbind(ctx, "u", "p", binding.ID, binding.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if revoking.State != string(BindRevoking) {
		t.Fatalf("state %s", revoking.State)
	}
	live, err := svc.DB.Queries().CountLiveBindings(ctx, row.ID)
	if err != nil || live != 1 {
		t.Fatalf("live bindings %d err %v", live, err)
	}
}

func TestFR46MountMismatchIsNotVerified(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	if _, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/data", ModeExclusive, row.Generation); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.Plan(ctx, "e", "rt")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.CommitPlan(ctx, "rt", 1, plan); err != nil {
		t.Fatal(err)
	}
	ok, err := svc.RecordMounts(ctx, "rt", 1, journal.MountInspection{
		Generation: "1",
		Mounts: []journal.MountView{{
			Source: "/wrong", Destination: "/data", Propagation: "rprivate", RW: true,
		}},
	})
	if err != nil || ok {
		t.Fatalf("match %v err %v", ok, err)
	}
}

func TestFR47UnknownWriterBlocksTheNextExclusivePlan(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	if _, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/data", ModeExclusive, row.Generation); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.Plan(ctx, "e", "rt")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.CommitPlan(ctx, "rt", 1, plan); err != nil {
		t.Fatal(err)
	}
	if err := svc.MarkUnknown(ctx, "rt"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt2", EnvironmentID: "e", ProjectID: "p", Generation: 2, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Plan(ctx, "e", "rt2"); err == nil || err != journal.ErrFenced && !os.IsExist(err) {
		if err != journal.ErrFenced {
			t.Fatalf("plan err %v", err)
		}
	}
}

func TestFR51ReservedTargetSymlinkAndFifoAreRejected(t *testing.T) {
	if err := ValidTarget("/proc"); err == nil {
		t.Fatal("reserved target accepted")
	}
	if err := ValidTarget("/data/../proc"); err == nil {
		t.Fatal("parent segment accepted")
	}
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := Import(root, filepath.Join(root, "link"), t.TempDir()); err == nil {
		t.Fatal("symlink escape accepted")
	}
	fifoDir := filepath.Join(root, "fifo")
	if err := os.Mkdir(fifoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(fifoDir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Import(root, fifoDir, filepath.Join(t.TempDir(), "out")); err == nil {
		t.Fatal("fifo accepted")
	}
}

func TestFR55MissingPayloadRequiresRecovery(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	if err := os.RemoveAll(filepath.Join(svc.Config.Root, "resources", row.ID, "payload")); err != nil {
		t.Fatal(err)
	}
	op, err := svc.DB.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	seen, err := svc.Inspect(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	if !seen.Unavailable {
		t.Fatalf("inspection %#v", seen)
	}
	got, err := svc.DB.Queries().GetStorageResource(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != string(ResRecovery) {
		t.Fatalf("state %s", got.State)
	}
}

func TestFR58DeleteIsRefusedWhileABindingExists(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	if _, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/data", ModeReadOnly, row.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteResource(ctx, "d", "p", row.ID, row.Generation, false); err == nil {
		t.Fatal("deleted a bound resource")
	}
}

func TestFR36SecondExclusiveAndReadOnlyAreRejected(t *testing.T) {
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	mustEnv(t, ctx, svc, "e2", "second")
	if _, err := svc.Bind(ctx, "a", "p", "e", row.ID, "/data", ModeExclusive, row.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Bind(ctx, "b", "p", "e2", row.ID, "/data", ModeExclusive, row.Generation); err == nil {
		t.Fatal("second exclusive binding accepted")
	}
	if _, err := svc.Bind(ctx, "c", "p", "e2", row.ID, "/data", ModeReadOnly, row.Generation); err == nil {
		t.Fatal("read-only binding accepted beside a writer")
	}
}

func TestFR51ReservedNestedAndSymlink(t *testing.T) {
	if err := ValidTarget("/run/platform"); err == nil {
		t.Fatal("reserved target /run/platform accepted")
	}
	if !TargetsOverlap("/work", "/work/src") {
		t.Fatal("nested targets were treated as distinct")
	}
	svc, ctx := readyService(t)
	row := mustCreateData(t, ctx, svc, "k")
	if _, err := svc.Bind(ctx, "a", "p", "e", row.ID, "/work", ModeReadOnly, row.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/work/src", ModeReadOnly, row.Generation); err == nil {
		t.Fatal("nested mount target accepted")
	}

	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(root, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	leak := filepath.Join(tree, "leak")
	if err := os.Symlink(secret, leak); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "out")
	if err := Import(root, tree, dest); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(dest, "leak"), &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFLNK {
		t.Fatal("symlink inside the import tree was followed")
	}
	if err := Import(root, leak, filepath.Join(t.TempDir(), "through")); err == nil {
		t.Fatal("symlink source path accepted")
	}
}

func TestFR51ImportKeepsAbsoluteAndDotdotSymlinkText(t *testing.T) {
	importRoot := t.TempDir()
	tree := filepath.Join(importRoot, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}

	absTarget := filepath.Join(t.TempDir(), "aic-not-created")
	const (
		absName      = "absolute"
		dotdotName   = "dotdot"
		dotdotTarget = "../aic-not-created"
	)
	if err := os.Symlink(absTarget, filepath.Join(tree, absName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotdotTarget, filepath.Join(tree, dotdotName)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(absTarget); !os.IsNotExist(err) {
		t.Fatalf("absolute target before import: %v", err)
	}

	destParent := t.TempDir()
	dest := filepath.Join(destParent, "out")
	outside := filepath.Join(destParent, "aic-not-created")
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("dotdot target before import: %v", err)
	}

	if err := Import(importRoot, tree, dest); err != nil {
		t.Fatal(err)
	}

	assertKept := func(name, target string) {
		t.Helper()
		path := filepath.Join(dest, name)
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			t.Fatal(err)
		}
		kind := st.Mode & unix.S_IFMT
		if kind == unix.S_IFREG {
			t.Fatalf("destination contains regular file %s", name)
		}
		if kind != unix.S_IFLNK {
			t.Fatalf("%s mode %#o, want symlink", name, st.Mode)
		}
		got, err := os.Readlink(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != target {
			t.Fatalf("Readlink %s = %q, want %q", name, got, target)
		}
	}
	assertKept(absName, absTarget)
	assertKept(dotdotName, dotdotTarget)

	if _, err := os.Lstat(absTarget); !os.IsNotExist(err) {
		t.Fatalf("import created absolute target %s: %v", absTarget, err)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("import created %s outside the destination: %v", outside, err)
	}
}

func TestChangeOwnerStaysFencedUntilDetach(t *testing.T) {
	for _, access := range []string{AccessVerifiedRO, AccessVerifiedRW, AccessUnknown} {
		t.Run(access, func(t *testing.T) {
			svc, ctx := remapService(t)
			row := mustCreateData(t, ctx, svc, "k")
			binding, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/data", ModeExclusive, row.Generation)
			if err != nil {
				t.Fatal(err)
			}
			mustMount(t, ctx, svc, row, binding, "rt", access)
			if _, err := svc.ChangeOwner(ctx, "own", "p", row.ID, row.Generation); !errors.Is(err, journal.ErrFenced) {
				t.Fatalf("change owner err %v", err)
			}
		})
	}

	svc, ctx := remapService(t)
	row := mustCreateData(t, ctx, svc, "k")
	binding, err := svc.Bind(ctx, "b", "p", "e", row.ID, "/data", ModeExclusive, row.Generation)
	if err != nil {
		t.Fatal(err)
	}
	mustMount(t, ctx, svc, row, binding, "rt", AccessDetached)
	got, err := svc.ChangeOwner(ctx, "own", "p", row.ID, row.Generation)
	if err != nil {
		t.Fatal(err)
	}
	uidStart, uid := subordinate(os.Getuid())
	gidStart, gid := subordinate(os.Getgid())
	if got.OwnerUid != int64(uidStart+uid) || got.OwnerGid != int64(gidStart+gid) {
		t.Fatalf("owner %d:%d", got.OwnerUid, got.OwnerGid)
	}
}

func TestFailpointAfterStagingPublishResumesTheSameResource(t *testing.T) {
	svc, ctx := readyService(t)
	t.Setenv("AIC_FAILPOINT", "after_staging_publish")
	if _, err := svc.CreateResource(ctx, "k", "p", KindData, "", "", 0, 0); !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("create err %v", err)
	}
	rows := mustResources(t, ctx, svc)
	if len(rows) != 1 || rows[0].State == string(ResReady) {
		t.Fatalf("before reconcile %#v", rows)
	}
	id := rows[0].ID
	t.Setenv("AIC_FAILPOINT", "")
	if err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	rows = mustResources(t, ctx, svc)
	if len(rows) != 1 || rows[0].ID != id || rows[0].State != string(ResReady) {
		t.Fatalf("after reconcile %#v", rows)
	}
	if _, err := os.Stat(filepath.Join(svc.Config.Root, "resources", id, "identity.marker")); err != nil {
		t.Fatal(err)
	}
}

func TestFailpointFsyncErrorDoesNotMarkReady(t *testing.T) {
	svc, ctx := readyService(t)
	t.Setenv("AIC_FAILPOINT", "fsync_error")
	if _, err := svc.CreateResource(ctx, "k", "p", KindData, "", "", 0, 0); !errors.Is(err, journal.ErrCrashed) {
		t.Fatalf("create err %v", err)
	}
	rows := mustResources(t, ctx, svc)
	if len(rows) != 1 || rows[0].State == string(ResReady) {
		t.Fatalf("fsync left %#v", rows)
	}
	id := rows[0].ID
	if _, err := os.Stat(filepath.Join(svc.Config.Root, "resources", id)); !os.IsNotExist(err) {
		t.Fatalf("published path err %v", err)
	}
	t.Setenv("AIC_FAILPOINT", "")
	if err := svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	rows = mustResources(t, ctx, svc)
	if len(rows) != 1 || rows[0].ID != id || rows[0].State != string(ResReady) {
		t.Fatalf("after reconcile %#v", rows)
	}
}

func TestFailpointQuarantineAndPurgeKeepTheSameTombstone(t *testing.T) {
	for _, point := range []string{"after_quarantine_rename", "mid_purge"} {
		t.Run(point, func(t *testing.T) {
			svc, ctx := readyService(t)
			row := mustCreateData(t, ctx, svc, "k")
			t.Setenv("AIC_FAILPOINT", point)
			if _, err := svc.DeleteResource(ctx, "d", "p", row.ID, row.Generation, false); !errors.Is(err, journal.ErrCrashed) {
				t.Fatalf("delete err %v", err)
			}
			rows := mustResources(t, ctx, svc)
			if len(rows) != 1 || rows[0].ID != row.ID || rows[0].State == string(ResReady) || rows[0].State == string(ResPurged) {
				t.Fatalf("before reconcile %#v", rows)
			}
			published := filepath.Join(svc.Config.Root, "resources", row.ID)
			if _, err := os.Stat(published); !os.IsNotExist(err) {
				t.Fatalf("published path still present: %v", err)
			}
			t.Setenv("AIC_FAILPOINT", "")
			if err := svc.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			rows = mustResources(t, ctx, svc)
			if len(rows) != 1 || rows[0].ID != row.ID || rows[0].State != string(ResPurged) {
				t.Fatalf("after reconcile %#v", rows)
			}
			if _, err := os.Stat(published); !os.IsNotExist(err) {
				t.Fatalf("purge replaced the resource path: %v", err)
			}
		})
	}
}

func TestStateTransitionsRejectUnlistedEvents(t *testing.T) {
	if _, ok := ApplyResource(ResReady, EvPublished); ok {
		t.Fatal("ready resource published again")
	}
	if _, ok := ApplyBinding(BindActive, BindDetached); ok {
		t.Fatal("active binding detached")
	}
	if !ApplyAccess(AccessUnknown, AccessVerifiedRO) || ApplyAccess(AccessVerifiedRO, AccessUnknown) {
		t.Fatal("access table")
	}
}

func readyService(t *testing.T) (*Service, context.Context) {
	t.Helper()
	db := openTestDB(t)
	ctx := context.Background()
	root := t.TempDir()
	imp := t.TempDir()
	if err := PrepareRoots(root, imp); err != nil {
		t.Fatal(err)
	}
	svc := New(db, Config{
		Root: root, ImportRoot: imp, GitTimeout: time.Second,
		JobUID: uint32(os.Getuid()), JobGID: uint32(os.Getgid()),
		UIDBase: 1, GIDBase: 1, IDCount: 8,
	})
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	mustEnv(t, ctx, svc, "e", "env")
	return svc, ctx
}

func mustEnv(t *testing.T, ctx context.Context, svc *Service, id, name string) {
	t.Helper()
	if err := svc.DB.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: id, ProjectID: "p", WorkspaceID: "w", Name: name, DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func remapService(t *testing.T) (*Service, context.Context) {
	t.Helper()
	svc, ctx := readyService(t)
	uidStart, uid := subordinate(os.Getuid())
	gidStart, gid := subordinate(os.Getgid())
	svc.Config.Remap = Remap{
		Enabled: true, User: "dockremap",
		SubuidStart: uidStart, SubuidCount: 8, SubgidStart: gidStart, SubgidCount: 8,
	}
	projectUID, projectGID := int64(uid), int64(gid)
	rows, err := svc.DB.Queries().SetProjectIdentity(ctx, sqlcgen.SetProjectIdentityParams{
		ProjectUid: &projectUID, ProjectGid: &projectGID, ID: "p",
	})
	if err != nil || rows != 1 {
		t.Fatalf("project identity rows %d err %v", rows, err)
	}
	return svc, ctx
}

// subordinate returns the file start and the container id whose sum is id,
// or start 0 and container id 1 when id is 0.
func subordinate(id int) (uint32, uint32) {
	if id <= 0 {
		return 0, 1
	}
	return uint32(id - 1), 1
}

func mustMount(t *testing.T, ctx context.Context, svc *Service, row sqlcgen.StorageResource, binding sqlcgen.StorageBinding, runtimeID, access string) {
	t.Helper()
	if row.PayloadDev == nil || row.PayloadIno == nil {
		t.Fatal("resource has no payload identity")
	}
	if err := svc.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: runtimeID, EnvironmentID: binding.EnvironmentID, ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertMountPlan(ctx, sqlcgen.InsertMountPlanParams{
		RuntimeInstanceID: runtimeID, Generation: 1, PlanHash: []byte("plan"), CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().InsertMountPlanEntry(ctx, sqlcgen.InsertMountPlanEntryParams{
		RuntimeInstanceID: runtimeID, BindingID: binding.ID, ResourceID: row.ID,
		Source: "/payload", Destination: binding.MountTarget, ReadOnly: 0,
		PayloadDev: *row.PayloadDev, PayloadIno: *row.PayloadIno,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.Queries().UpsertMountInstance(ctx, sqlcgen.UpsertMountInstanceParams{
		RuntimeInstanceID: runtimeID, BindingID: binding.ID, Generation: 1, Access: access, ObservedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
}

func mustResources(t *testing.T, ctx context.Context, svc *Service) []sqlcgen.StorageResource {
	t.Helper()
	rows, err := svc.DB.Queries().ListStorageResourcesByProject(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func mustCreateData(t *testing.T, ctx context.Context, svc *Service, key string) sqlcgen.StorageResource {
	t.Helper()
	row, err := svc.CreateResource(ctx, key, "p", KindData, "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != string(ResReady) {
		t.Fatalf("state %s", row.State)
	}
	return row
}

func openTestDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func migrationsDir(t *testing.T) string {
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
			t.Fatal("migrations directory not found")
		}
		dir = parent
	}
}
