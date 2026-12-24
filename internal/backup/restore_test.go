package backup

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR65RestorePublishesAndRewrites(t *testing.T) {
	src := seedExport(t)
	target := t.TempDir()
	in := RestoreInput{
		From: src.export, DB: filepath.Join(target, "aic.db"), Migrations: src.migrations,
		StorageRoot: filepath.Join(target, "storage"), CADir: filepath.Join(target, "ca"),
		Socket: filepath.Join(target, "aicd.sock"), Remap: storage.OwnerMap{},
		UIDBase: 1, GIDBase: 1, IDCount: 8,
	}
	if err := os.MkdirAll(in.CADir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Restore(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(in.StorageRoot, "resources", src.resourceID, "payload", "note.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep" {
		t.Fatalf("payload %q", got)
	}
	db, err := store.Open(in.DB, src.migrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	barrier, err := db.Queries().GetMaintenanceBarrier(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if barrier.Closed != 0 {
		t.Fatal("barrier still closed")
	}
	restore, err := db.Queries().GetRestoreState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restore.Pending != 1 {
		t.Fatal("restore pending is not set")
	}
	env, err := db.Queries().GetEnvironment(context.Background(), "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.DesiredState != "STOPPED" || env.DesiredRevision < 2 {
		t.Fatalf("desired %+v", env)
	}
	row, err := db.Queries().GetStorageResource(context.Background(), src.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ident, ok, err := storage.Host{Root: in.StorageRoot}.InspectPublished(src.resourceID)
	if err != nil || !ok {
		t.Fatalf("published %v %v", ok, err)
	}
	if row.PayloadIno == nil || *row.PayloadIno != ident.PayloadIno {
		t.Fatalf("inode %+v want %d", row.PayloadIno, ident.PayloadIno)
	}
	export, err := db.Queries().GetBackupExport(context.Background(), src.exportID)
	if err != nil {
		t.Fatal(err)
	}
	if export.State != "AVAILABLE" {
		t.Fatalf("export state %s", export.State)
	}
	epoch, err := db.Queries().GetInstallationState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if epoch.InstallationEpoch <= src.epoch {
		t.Fatalf("epoch %d", epoch.InstallationEpoch)
	}
}

func TestFR64RestoreOwnsPayloadDirectory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("payload directory ownership needs root")
	}
	src := seedExportOwner(t, 65534, 65534)
	target := t.TempDir()
	in := RestoreInput{
		From: src.export, DB: filepath.Join(target, "aic.db"), Migrations: src.migrations,
		StorageRoot: filepath.Join(target, "storage"), CADir: filepath.Join(target, "ca"),
		Socket: filepath.Join(target, "aicd.sock"), UIDBase: 1, GIDBase: 1, IDCount: 8,
	}
	if err := os.MkdirAll(in.CADir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Restore(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(in.StorageRoot, "resources", src.resourceID, "payload"))
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("payload stat")
	}
	if st.Uid != 65534 || st.Gid != 65534 {
		t.Fatalf("payload directory owner %d:%d", st.Uid, st.Gid)
	}
}

func TestBR06RejectsChangedPayload(t *testing.T) {
	src := seedExport(t)
	path := filepath.Join(src.export, "resources", src.resourceID, "payload", "note.txt")
	if err := os.WriteFile(path, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	in := RestoreInput{
		From: src.export, DB: filepath.Join(target, "aic.db"), Migrations: src.migrations,
		StorageRoot: filepath.Join(target, "storage"), CADir: filepath.Join(target, "ca"),
		Socket: filepath.Join(target, "aicd.sock"), UIDBase: 1, GIDBase: 1, IDCount: 8,
	}
	if err := Restore(context.Background(), in); err == nil {
		t.Fatal("changed payload accepted")
	}
	if _, err := os.Stat(in.DB); err == nil {
		t.Fatal("database published after a rejected restore")
	}
	if entries, err := os.ReadDir(filepath.Join(in.StorageRoot, "resources")); err == nil && len(entries) > 0 {
		t.Fatal("payload published after a rejected restore")
	}
}

func TestBR06RejectsExtraResource(t *testing.T) {
	src := seedExport(t)
	if err := os.MkdirAll(filepath.Join(src.export, "resources", "extra", "payload"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	in := RestoreInput{
		From: src.export, DB: filepath.Join(target, "aic.db"), Migrations: src.migrations,
		StorageRoot: filepath.Join(target, "storage"), CADir: filepath.Join(target, "ca"),
		Socket: filepath.Join(target, "aicd.sock"), UIDBase: 1, GIDBase: 1, IDCount: 8,
	}
	if err := Restore(context.Background(), in); err == nil {
		t.Fatal("extra resource accepted")
	}
	if _, err := os.Stat(in.DB); err == nil {
		t.Fatal("database published after a rejected restore")
	}
}

func TestBR06RejectsDirtyTarget(t *testing.T) {
	src := seedExport(t)
	target := t.TempDir()
	dbPath := filepath.Join(target, "aic.db")
	if err := os.WriteFile(dbPath, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := RestoreInput{
		From: src.export, DB: dbPath, Migrations: src.migrations,
		StorageRoot: filepath.Join(target, "storage"), CADir: filepath.Join(target, "ca"),
		Socket: filepath.Join(target, "aicd.sock"), UIDBase: 1, GIDBase: 1, IDCount: 8,
	}
	if err := Restore(context.Background(), in); err == nil {
		t.Fatal("dirty target accepted")
	}
}

type seededExport struct {
	export, migrations, resourceID, exportID string
	epoch                                    int64
}

func seedExport(t *testing.T) seededExport {
	t.Helper()
	return seedExportOwner(t, os.Getuid(), os.Getgid())
}

func seedExportOwner(t *testing.T, uid, gid int) seededExport {
	t.Helper()
	db := openBackupDB(t)
	ctx := context.Background()
	migrations := findMigrations(t)
	storageRoot := t.TempDir()
	importRoot := t.TempDir()
	if err := storage.PrepareRoots(storageRoot, importRoot); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "env", DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "STOPPED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	resourceID := "res1"
	if err := db.Queries().InsertStorageResource(ctx, sqlcgen.InsertStorageResourceParams{
		ID: resourceID, ProjectID: "p", Kind: "DATA", State: "PROVISIONING", Generation: 1,
		BackendObjectID: resourceID, OwnerUid: int64(uid), OwnerGid: int64(gid), CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	ident, err := storage.Host{Root: storageRoot, UID: os.Getuid(), GID: os.Getgid()}.Publish(resourceID, func(stage string) error {
		payload := filepath.Join(stage, "payload")
		if err := os.MkdirAll(payload, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(payload, "note.txt"), []byte("keep"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	dev, ino := ident.MarkerDev, ident.MarkerIno
	pdev, pino := ident.PayloadDev, ident.PayloadIno
	if _, err := db.Queries().MarkStorageResourceReady(ctx, sqlcgen.MarkStorageResourceReadyParams{
		IdentityDev: &dev, IdentityIno: &ino, PayloadDev: &pdev, PayloadIno: &pino, ID: resourceID, Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}
	epoch, err := db.Queries().GetInstallationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exportRoot := t.TempDir()
	svc := &Service{
		DB: db, Docker: quietDocker{},
		Config: Config{ExportRoot: exportRoot, StorageRoot: storageRoot, Version: "t", Commit: "c"},
	}
	row, err := svc.Create(ctx, "nightly", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitAvailable(t, svc, row.ID)
	return seededExport{
		export: filepath.Join(exportRoot, "nightly"), migrations: migrations,
		resourceID: resourceID, exportID: row.ID, epoch: epoch.InstallationEpoch,
	}
}

func waitAvailable(t *testing.T, svc *Service, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err := svc.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == "AVAILABLE" {
			return
		}
		if got.State == "FAILED" {
			t.Fatalf("export failed: %s", got.Failure)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("export did not become AVAILABLE")
}

func findMigrations(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "migrations", "001_lifecycle.sql")); err == nil {
			return filepath.Join(dir, "migrations")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations not found")
		}
		dir = parent
	}
}
