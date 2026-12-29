package install

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRollbackTruncatedCopyLeavesOriginals(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	live := seedLiveState(t, fx)
	fx.writeStub(t, "cp", `#!/bin/sh
/bin/cp "$@"
dest=""
for arg in "$@"; do dest=$arg; done
if [ -f "$dest/resources/res1/payload/hello.txt" ]; then
  printf 'xx' > "$dest/resources/res1/payload/hello.txt"
fi
exit 0
`)
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback accepted a truncated nested copy")
	}
	if !strings.Contains(out, "copy") && !strings.Contains(out, "aside") && !strings.Contains(out, "differ") {
		t.Fatalf("truncated copy refusal: %s", out)
	}
	assertLiveState(t, live)
}

func TestRollbackCorruptExportLeavesOriginalsAndServices(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	if err := os.WriteFile(filepath.Join(export, "aic.db"), []byte("not-a-database"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx.preparePrevious(t)
	live := seedLiveState(t, fx)
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback accepted a corrupt export")
	}
	if !strings.Contains(out, "verify") && !strings.Contains(out, "backup") && !strings.Contains(out, "checksum") && !strings.Contains(out, "export") {
		t.Fatalf("corrupt export refusal: %s", out)
	}
	assertLiveState(t, live)
	if _, err := os.Stat(filepath.Join(fx.stub, "aicd-stopped")); err == nil {
		t.Fatal("rollback stopped services before validating the export")
	}
}

func TestRollbackMissingQuotaToolLeavesOriginalsAndServices(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	live := seedLiveState(t, fx)
	if err := os.Remove(filepath.Join(fx.stub, "xfs_quota")); err != nil {
		t.Fatal(err)
	}
	aside := fx.asideDir(t)
	out, err := fx.runEnv([]string{"PATH=" + fx.stub + ":/usr/bin:/bin"}, "install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback continued without xfs_quota")
	}
	if !strings.Contains(out, "xfs_quota") {
		t.Fatalf("missing tool refusal: %s", out)
	}
	assertLiveState(t, live)
	if _, err := os.Stat(filepath.Join(fx.stub, "aicd-stopped")); err == nil {
		t.Fatal("rollback stopped services before checking xfs_quota")
	}
}

func TestRollbackIncompletePreviousReleaseLeavesOriginalsAndServices(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	if err := os.Remove(filepath.Join(fx.root, "usr/lib/aic/previous/aic-sidecar")); err != nil {
		t.Fatal(err)
	}
	live := seedLiveState(t, fx)
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback accepted a previous release without aic-sidecar")
	}
	if !strings.Contains(out, "previous") || !strings.Contains(out, "aic-sidecar") {
		t.Fatalf("incomplete previous refusal: %s", out)
	}
	assertLiveState(t, live)
	if _, err := os.Stat(filepath.Join(fx.stub, "aicd-stopped")); err == nil {
		t.Fatal("rollback stopped services before checking the previous release")
	}
}

func TestRollbackFailedRestorePrintsUndoCommand(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	seedLiveState(t, fx)
	fx.writeFile(t, filepath.Join(fx.stub, "restore-fail"), "1")
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback succeeded after restore failed")
	}
	if !strings.Contains(out, "rollback-undo.sh") || !strings.Contains(out, aside) {
		t.Fatalf("failed restore did not print the undo script: %s", out)
	}
	if strings.Contains(out, "cp -a") && strings.Contains(out, "storage") && !strings.Contains(out, "aic.db-wal") {
		t.Fatalf("failed restore still printed the incomplete put-back command: %s", out)
	}
}

func TestRollbackQuotaFailureAfterRemovalPrintsUndo(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	seedLiveState(t, fx)
	fx.writeStub(t, "xfs_quota", `#!/bin/sh
echo "Accounting: ON"
echo "Enforcement: ON"
case "$*" in
  *limit*) echo "quota clear failed" >&2; exit 1 ;;
esac
exit 0
`)
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback succeeded after quota clear failed")
	}
	if !strings.Contains(out, "rollback-undo.sh") {
		t.Fatalf("quota failure after removal did not print undo: %s", out)
	}
}

func TestRollbackClearsQuotaOnStorageMountAndStagingIDs(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	storage := seedLiveState(t, fx).storage
	if err := os.MkdirAll(filepath.Join(storage, "staging", "stg1"), 0o700); err != nil {
		t.Fatal(err)
	}
	fx.writeStub(t, "xfs_io", `#!/bin/sh
dir=""
for arg in "$@"; do dir=$arg; done
case "$dir" in
  */resources/res1) echo "fsxattr.projid = 42" ;;
  */staging/stg1) echo "fsxattr.projid = 7" ;;
  */resources/zero|*/staging/zero) echo "fsxattr.projid = 0" ;;
  *) echo "fsxattr.projid = 42" ;;
esac
`)
	if err := os.MkdirAll(filepath.Join(storage, "resources", "zero"), 0o700); err != nil {
		t.Fatal(err)
	}
	fx.writeStub(t, "xfs_quota", `#!/bin/sh
echo "$@" >> "${AIC_ROOT}/stub/xfs_quota.log"
echo "Accounting: ON"
echo "Enforcement: ON"
exit 0
`)
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	log := readFile(t, filepath.Join(fx.stub, "xfs_quota.log"))
	mount := storageMount(t, storage)
	usedMount := false
	clearedStaging := false
	for _, line := range strings.Split(log, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[len(fields)-1] == mount {
			usedMount = true
		}
		if strings.Contains(line, "limit") && strings.Contains(line, " 7") {
			clearedStaging = true
		}
	}
	if !usedMount {
		t.Fatalf("quota clear did not use storage mount %s: %s", mount, log)
	}
	if !clearedStaging {
		t.Fatalf("staging project id 7 was not cleared: %s", log)
	}
	if strings.Contains(log, "limit -p bhard=0 ihard=0 0") {
		t.Fatalf("project id 0 was cleared: %s", log)
	}
}

func TestRollbackRefusesWhenQuotaReadbackStillLimited(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	seedLiveState(t, fx)
	fx.writeStub(t, "xfs_quota", `#!/bin/sh
echo "Accounting: ON"
echo "Enforcement: ON"
case "$*" in
  *report*)
    echo "#42 8 0 4 0 00 [--------]"
    ;;
  *quota*)
    echo "Disk quotas for Project #42 (42)"
    echo "Filesystem  Blocks  Quota  Limit  Grace  Files  Quota  Limit  Grace"
    echo "/x  8  0  4  00 [--------]  1  0  2  00 [--------]"
    ;;
esac
exit 0
`)
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback accepted project limits that remained after a successful xfs_quota exit")
	}
	if !strings.Contains(out, "42") && !strings.Contains(out, "limit") && !strings.Contains(out, "quota") {
		t.Fatalf("quota readback refusal: %s", out)
	}
}

func TestRollbackUndoRestoresAsideStateAndQuotas(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	live := seedLiveState(t, fx)
	fx.writeFile(t, filepath.Join(fx.stub, "restore-fail"), "1")
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback succeeded after restore failed")
	}
	undo := filepath.Join(fx.repo, "install/rollback-undo.sh")
	if _, err := os.Stat(undo); err != nil {
		t.Fatalf("rollback-undo.sh is missing: %v\n%s", err, out)
	}
	if err := os.Remove(filepath.Join(fx.stub, "restore-fail")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	out, err = fx.run("install/rollback-undo.sh", aside)
	if err != nil {
		t.Fatalf("undo: %v\n%s", err, out)
	}
	assertLiveState(t, live)
}

func TestRequireInactiveRejectsEmptyFailedAndDeactivating(t *testing.T) {
	for _, tc := range []struct {
		name string
		stub string
		want string
	}{
		{"empty", "empty-active", "inactive"},
		{"failed-systemctl", "fail-active", "inactive"},
		{"deactivating", "deactivating", "deactivating"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t)
			fx.installAndFill(t)
			fx.writeFile(t, filepath.Join(fx.stub, tc.stub), "1")
			out, err := fx.run("install/uninstall.sh")
			if err == nil {
				t.Fatalf("uninstall accepted systemctl state %s", tc.name)
			}
			if !strings.Contains(out, "inactive") && !strings.Contains(out, tc.want) && !strings.Contains(out, "active") {
				t.Fatalf("inactive refusal for %s: %s", tc.name, out)
			}
			if _, err := os.Stat(filepath.Join(fx.root, "usr/lib/aic/aicd")); err != nil {
				t.Fatal("uninstall removed aicd after an unsafe unit state")
			}
		})
	}
}

func nextRelease(t *testing.T, fx *fixture) string {
	t.Helper()
	dir := filepath.Join(fx.root, "release-two")
	fx.writeRelease(t, dir, "two")
	return dir
}

func TestUpgradeFailingInstallDoesNotPublishTruncatedFile(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := snapshotLivePrograms(t, fx)
	next := nextRelease(t, fx)
	fx.writeStub(t, "install", `#!/bin/sh
dest=""
for arg in "$@"; do dest=$arg; done
case "$dest" in
  */usr/lib/aic/previous/*) exec /usr/bin/install "$@" ;;
  */usr/lib/aic/aicd.new)
    printf 'xx' > "$dest"
    echo "No space left on device" >&2
    exit 1
    ;;
esac
exec /usr/bin/install "$@"
`)
	out, err := fx.run("install/upgrade.sh", next)
	if err == nil {
		t.Fatal("upgrade ignored a failing install")
	}
	if !strings.Contains(out, "replace") && !strings.Contains(out, "space") && !strings.Contains(out, "previous") {
		t.Fatalf("failing install refusal: %s", out)
	}
	assertProgramSnapshot(t, fx, before)
}

func TestUpgradeFailingMoveRestoresWholePreviousSet(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := snapshotLivePrograms(t, fx)
	next := nextRelease(t, fx)
	fx.writeStub(t, "mv", `#!/bin/sh
dest=""
for arg in "$@"; do dest=$arg; done
case "$dest" in
  */usr/lib/aic/aic-sidecar)
    echo "mv failed" >&2
    exit 1
    ;;
esac
exec /bin/mv "$@"
`)
	out, err := fx.run("install/upgrade.sh", next)
	if err == nil {
		t.Fatal("upgrade ignored a failing mv")
	}
	if !strings.Contains(out, "replace") && !strings.Contains(out, "mv") && !strings.Contains(out, "previous") {
		t.Fatalf("failing mv refusal: %s", out)
	}
	assertProgramSnapshot(t, fx, before)
}

func TestUpgradeFailingMigrationCopyRestoresWholePreviousSet(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := snapshotLivePrograms(t, fx)
	next := nextRelease(t, fx)
	fx.writeStub(t, "install", `#!/bin/sh
dest=""
src=""
prev=""
for arg in "$@"; do
  src=$prev
  prev=$arg
  dest=$arg
done
case "$dest" in
  */usr/lib/aic/previous/*) exec /usr/bin/install "$@" ;;
  */usr/lib/aic/migrations/*.sql)
    case "$src" in
      */release-two/*)
        echo "migration copy failed" >&2
        exit 1
        ;;
    esac
    ;;
esac
exec /usr/bin/install "$@"
`)
	_, err := fx.run("install/upgrade.sh", next)
	if err == nil {
		t.Fatal("upgrade ignored a failing migration copy")
	}
	assertProgramSnapshot(t, fx, before)
}

func TestUpgradeLeftoverNewFileRestoresWholePreviousSet(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := snapshotLivePrograms(t, fx)
	next := nextRelease(t, fx)
	fx.writeStub(t, "mv", `#!/bin/sh
dest=""
for arg in "$@"; do dest=$arg; done
case "$dest" in
  */usr/lib/aic/aic-launcher)
    mkdir -p "${AIC_ROOT}/usr/lib/aic/aic-sidecar.new"
    echo "mv failed" >&2
    exit 1
    ;;
esac
exec /bin/mv "$@"
`)
	out, err := fx.run("install/upgrade.sh", next)
	if err == nil {
		assertProgramSnapshot(t, fx, before)
		t.Fatal("upgrade succeeded with a leftover temporary path")
	}
	if strings.Contains(out, "previous files were restored") {
		assertProgramSnapshot(t, fx, before)
	}
	assertProgramSnapshot(t, fx, before)
}

func TestUpgradeWrapperInstallFailureRestoresWholePreviousSet(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := snapshotLivePrograms(t, fx)
	next := nextRelease(t, fx)
	fx.writeStub(t, "install", `#!/bin/sh
dest=""
for arg in "$@"; do dest=$arg; done
case "$dest" in
  */usr/lib/aic/previous/*) exec /usr/bin/install "$@" ;;
  */usr/lib/aic/common.sh)
    echo "wrapper install failed" >&2
    exit 1
    ;;
esac
exec /usr/bin/install "$@"
`)
	_, err := fx.run("install/upgrade.sh", next)
	if err == nil {
		t.Fatal("upgrade ignored a failing wrapper install")
	}
	assertProgramSnapshot(t, fx, before)
}

func TestUpgradeWaitsWhileUnitStaysActive(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	fx.writeFile(t, filepath.Join(fx.stub, "version-delay"), "1")
	start := time.Now()
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err != nil {
		t.Fatalf("upgrade stopped waiting while aicd stayed active: %v\n%s", err, out)
	}
	if time.Since(start) < 5*time.Second {
		t.Fatalf("upgrade did not wait past the old five second bound: %s", out)
	}
	if !strings.Contains(out, "version") && !strings.Contains(out, "waiting") {
		t.Fatalf("upgrade did not print what it was waiting for: %s", out)
	}
}

func TestUpgradeFailsWhenUnitFailsDuringWait(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	fx.writeFile(t, filepath.Join(fx.stub, "version-fail"), "1")
	fx.writeFile(t, filepath.Join(fx.stub, "fail-after-start"), "1")
	start := time.Now()
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade accepted a failed aicd unit")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("upgrade waited after the unit failed: %s", out)
	}
	if !strings.Contains(out, "rollback") {
		t.Fatalf("unit failure did not point to rollback: %s", out)
	}
}

func TestInstallFillKeepsGatewayFileIdentity(t *testing.T) {
	fx := newFixture(t)
	if err := os.MkdirAll(filepath.Join(fx.root, "etc/aic"), 0o750); err != nil {
		t.Fatal(err)
	}
	gw := filepath.Join(fx.root, "etc/aic/gateway.env")
	body := readFile(t, filepath.Join(fx.repo, "install/gateway.env"))
	if err := os.WriteFile(gw, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(gw, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(gw, -1, 100); err != nil {
		// The guest unit run is not root, so a foreign group cannot be set.
		// The inode, mode, and current owner still have to survive install.
		if err := os.Chown(gw, os.Getuid(), os.Getgid()); err != nil {
			t.Fatal(err)
		}
	}
	before := fileIdentity(t, gw)
	out, err := fx.run("install/install.sh", fx.release)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	after := fileIdentity(t, gw)
	if before.ino != after.ino {
		t.Fatalf("fill_if_empty replaced gateway.env inode %d with %d", before.ino, after.ino)
	}
	if after.mode != 0o640 {
		t.Fatalf("gateway.env mode %o, want 0640", after.mode)
	}
	if before.uid != after.uid || before.gid != after.gid {
		t.Fatalf("gateway.env owner %d:%d became %d:%d", before.uid, before.gid, after.uid, after.gid)
	}
}

func TestInstallRefusesWhenAlreadyInstalled(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	before := snapshotLivePrograms(t, fx)
	marker := filepath.Join(fx.root, "usr/lib/aic/aicd")
	if err := os.WriteFile(marker, []byte("#!/bin/sh\necho kept\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	before["aicd"] = "#!/bin/sh\necho kept\n"
	out, err := fx.run("install/install.sh", fx.release)
	if err == nil {
		t.Fatal("install replaced programs on an installed host")
	}
	if !strings.Contains(out, "upgrade") {
		t.Fatalf("already-installed refusal did not point to upgrade: %s", out)
	}
	assertProgramSnapshot(t, fx, before)
}

func TestInstallWorksAfterUninstall(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	out, err := fx.run("install/uninstall.sh")
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	out, err = fx.run("install/install.sh", fx.release)
	if err != nil {
		t.Fatalf("reinstall after uninstall: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(fx.root, "usr/lib/aic/aicd")); err != nil {
		t.Fatal("reinstall after uninstall did not restore aicd")
	}
}

func TestValidateReleaseRequiresEveryFileInChecksums(t *testing.T) {
	fx := newFixture(t)
	sums := readFile(t, filepath.Join(fx.release, "SHA256SUMS"))
	var kept []string
	for _, line := range strings.Split(sums, "\n") {
		if strings.Contains(line, "migrations/001.sql") {
			continue
		}
		if line != "" {
			kept = append(kept, line)
		}
	}
	if err := os.WriteFile(filepath.Join(fx.release, "SHA256SUMS"), []byte(strings.Join(kept, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/install.sh", fx.release)
	if err == nil {
		t.Fatal("install accepted a release whose migration was not listed in SHA256SUMS")
	}
	if !strings.Contains(out, "SHA256SUMS") && !strings.Contains(out, "001.sql") {
		t.Fatalf("unlisted file refusal: %s", out)
	}
}

func TestVMSuiteBranchesRebootPhaseAndDropsSudoUser(t *testing.T) {
	body := readFile(t, filepath.Join(repoRoot(t), "test/qualification/install/gates.sh"))
	reboot := strings.Index(body, "after-uninstall-reboot")
	install := strings.Index(body, "install.sh")
	if reboot < 0 || install < 0 || reboot > install {
		t.Fatal("after-uninstall-reboot is not branched before install")
	}
	if strings.Contains(body, "sudo -u") {
		t.Fatal("VM suite still depends on sudo -u")
	}
	if !strings.Contains(body, "rollback-undo.sh") {
		t.Fatal("VM suite does not run the undo script after a failed restore")
	}
}

type liveState struct {
	db, wal, shm, nested, ca, storage            string
	dbBody, walBody, shmBody, nestedBody, caBody string
}

func seedLiveState(t *testing.T, fx *fixture) liveState {
	t.Helper()
	platform := filepath.Join(fx.root, "var/lib/aic/platform")
	storage := filepath.Join(platform, "storage")
	nested := filepath.Join(storage, "resources", "res1", "payload", "hello.txt")
	if err := os.MkdirAll(filepath.Dir(nested), 0o700); err != nil {
		t.Fatal(err)
	}
	state := liveState{
		db:         filepath.Join(platform, "aic.db"),
		wal:        filepath.Join(platform, "aic.db-wal"),
		shm:        filepath.Join(platform, "aic.db-shm"),
		nested:     nested,
		ca:         filepath.Join(platform, "ca", "ca.crt"),
		storage:    storage,
		dbBody:     "live-db",
		walBody:    "live-wal",
		shmBody:    "live-shm",
		nestedBody: "keep-me",
		caBody:     "live-ca",
	}
	for _, pair := range [][2]string{
		{state.db, state.dbBody},
		{state.wal, state.walBody},
		{state.shm, state.shmBody},
		{state.nested, state.nestedBody},
		{state.ca, state.caBody},
	} {
		if err := os.MkdirAll(filepath.Dir(pair[0]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[0], []byte(pair[1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return state
}

func assertLiveState(t *testing.T, state liveState) {
	t.Helper()
	for _, pair := range [][2]string{
		{state.db, state.dbBody},
		{state.wal, state.walBody},
		{state.shm, state.shmBody},
		{state.nested, state.nestedBody},
		{state.ca, state.caBody},
	} {
		got, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatalf("original %s is missing: %v", pair[0], err)
		}
		if string(got) != pair[1] {
			t.Fatalf("original %s = %q, want %q", pair[0], got, pair[1])
		}
	}
}

func snapshotLivePrograms(t *testing.T, fx *fixture) map[string]string {
	t.Helper()
	lib := filepath.Join(fx.root, "usr/lib/aic")
	out := map[string]string{}
	for _, name := range []string{"aicd", "aic", "aic-fw", "aic-sidecar", "aic-gateway", "aic-launcher", "aicd-start", "aic-gateway-start", "common.sh", "aic-fw-boot", "release", "SHA256SUMS"} {
		path := filepath.Join(lib, name)
		body, err := os.ReadFile(path)
		if err != nil {
			out[name] = ""
			continue
		}
		out[name] = string(body)
	}
	out["usr-bin-aic"] = readFile(t, filepath.Join(fx.root, "usr/bin/aic"))
	entries, err := os.ReadDir(filepath.Join(lib, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name()+"="+readFile(t, filepath.Join(lib, "migrations", entry.Name())))
	}
	out["migrations"] = strings.Join(names, ",")
	return out
}

func assertProgramSnapshot(t *testing.T, fx *fixture, before map[string]string) {
	t.Helper()
	after := snapshotLivePrograms(t, fx)
	for name, want := range before {
		if after[name] != want {
			t.Fatalf("live %s changed\nbefore %q\nafter %q", name, want, after[name])
		}
	}
}

type ident struct {
	ino  uint64
	uid  uint32
	gid  uint32
	mode os.FileMode
}

func fileIdentity(t *testing.T, path string) ident {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("stat sys")
	}
	return ident{ino: st.Ino, uid: st.Uid, gid: st.Gid, mode: info.Mode().Perm()}
}

func storageMount(t *testing.T, path string) string {
	t.Helper()
	cmdPath := path
	for {
		if _, err := os.Stat(cmdPath); err == nil {
			break
		}
		parent := filepath.Dir(cmdPath)
		if parent == cmdPath {
			t.Fatalf("no existing path for %s", path)
		}
		cmdPath = parent
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	best := ""
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mount := fields[4]
		if strings.HasPrefix(cmdPath, mount) && len(mount) > len(best) {
			best = mount
		}
	}
	if best == "" {
		t.Fatalf("mount for %s not found", path)
	}
	return best
}

func (fx *fixture) writeStub(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fx.stub, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}
