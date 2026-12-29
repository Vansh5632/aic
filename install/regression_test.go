package install

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUninstallLeavesEveryRemainingUnitPath(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	if err := os.WriteFile(filepath.Join(fx.root, "var/lib/aic/fw/boot.nft"), []byte("boot\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/uninstall.sh")
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	unitDir := filepath.Join(fx.root, "etc/systemd/system")
	err = filepath.Walk(unitDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		body := readFile(t, path)
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "ExecStart=") && !strings.HasPrefix(line, "ExecStartPre=") {
				continue
			}
			value := strings.TrimPrefix(strings.TrimPrefix(line, "ExecStart="), "ExecStartPre=")
			fields := strings.Fields(value)
			if len(fields) == 0 {
				continue
			}
			bin := fields[0]
			if strings.HasPrefix(bin, fx.root) || strings.HasPrefix(bin, "/") {
				check := bin
				if strings.HasPrefix(bin, "/") && !strings.HasPrefix(bin, fx.root) {
					check = filepath.Join(fx.root, bin)
				}
				if _, statErr := os.Stat(check); statErr != nil {
					t.Errorf("remaining unit %s runs missing path %s", path, bin)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(fx.root, "usr/lib/aic/aic-fw-boot"),
		filepath.Join(fx.root, "usr/lib/aic/common.sh"),
		filepath.Join(fx.root, "etc/aic/aicd.env"),
		filepath.Join(fx.root, "var/lib/aic/fw/boot.nft"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("uninstall removed required path %s", path)
		}
	}
}

func TestInstallDoesNotInstallDockerDropIn(t *testing.T) {
	fx := newFixture(t)
	out, err := fx.run("install/install.sh", fx.release)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	dropIn := filepath.Join(fx.root, "etc/systemd/system/docker.service.d/10-aic-fw.conf")
	if _, err := os.Stat(dropIn); err == nil {
		t.Fatal("install wrote the Docker drop-in before boot.nft exists")
	}
}

func TestEnableInstallsDockerDropInAfterBootGuard(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	out, err := fx.run("install/enable.sh")
	if err != nil {
		t.Fatalf("enable: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(fx.root, "var/lib/aic/fw/boot.nft")); err != nil {
		t.Fatal("enable did not render boot.nft")
	}
	if _, err := os.Stat(filepath.Join(fx.root, "etc/systemd/system/docker.service.d/10-aic-fw.conf")); err != nil {
		t.Fatal("enable did not install the Docker drop-in")
	}
}

// Docker does not start when the boot guard script fails.
func TestFR89BootGuardReadsTheWholeRuleListing(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	if out, err := fx.run("install/aic-fw-boot"); err != nil {
		t.Fatalf("aic-fw-boot: %v\n%s", err, out)
	}
}

func TestGatewayConfigModesHideDaemonFile(t *testing.T) {
	fx := newFixture(t)
	out, err := fx.run("install/install.sh", fx.release)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	etc := filepath.Join(fx.root, "etc/aic")
	info, err := os.Stat(etc)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o750 {
		t.Fatalf("/etc/aic mode %o, want 0750", info.Mode().Perm())
	}
	daemon, err := os.Stat(filepath.Join(etc, "aicd.env"))
	if err != nil {
		t.Fatal(err)
	}
	if daemon.Mode().Perm() != 0o600 {
		t.Fatalf("aicd.env mode %o, want 0600", daemon.Mode().Perm())
	}
	gateway, err := os.Stat(filepath.Join(etc, "gateway.env"))
	if err != nil {
		t.Fatal(err)
	}
	if gateway.Mode().Perm() != 0o640 {
		t.Fatalf("gateway.env mode %o, want 0640", gateway.Mode().Perm())
	}
}

func TestGatewayStartDoesNotRequireRoot(t *testing.T) {
	root := repoRoot(t)
	body := readFile(t, filepath.Join(root, "install/aic-gateway-start"))
	if strings.Contains(body, "aic_init_paths\n") {
		t.Fatal("aic-gateway-start still calls aic_init_paths, which refuses a non-root user")
	}
}

func TestUpgradeFailsClosedWhenDockerPsFails(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "fail")
	before := readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade treated a failed docker ps as no running container")
	}
	if !strings.Contains(out, "docker") {
		t.Fatalf("docker failure was not named: %s", out)
	}
	if readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd")) != before {
		t.Fatal("upgrade changed files after docker ps failed")
	}
}

func TestUpgradeRejectsReleaseWithoutChecksums(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	if err := os.Remove(filepath.Join(fx.release, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade accepted a release without SHA256SUMS")
	}
	if !strings.Contains(out, "SHA256SUMS") {
		t.Fatalf("checksum refusal: %s", out)
	}
	if readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd")) != before {
		t.Fatal("upgrade changed files before validating the release")
	}
}

func TestUpgradeMidReplaceFailureRestoresPrevious(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	lib := filepath.Join(fx.root, "usr/lib/aic")
	if err := os.Mkdir(filepath.Join(lib, "aic-launcher.new"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade succeeded after a replace failure")
	}
	if readFile(t, filepath.Join(lib, "aicd")) != before {
		t.Fatalf("previous aicd was not restored: %s", out)
	}
}

func TestUpgradeReplacesExactMigrationSet(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	live := filepath.Join(fx.root, "usr/lib/aic/migrations")
	if err := os.WriteFile(filepath.Join(live, "999_old.sql"), []byte("-- old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(fx.root, "release-two")
	fx.writeRelease(t, next, "two")
	if err := os.Remove(filepath.Join(next, "migrations", "001.sql")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(next, "migrations", "002.sql"), []byte("-- two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fx.writeChecksums(t, next)
	out, err := fx.run("install/upgrade.sh", next)
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	got := migrationSet(t, live)
	if strings.Join(got, ",") != "002.sql" {
		t.Fatalf("live migrations %v, want [002.sql]", got)
	}
	prev := migrationSet(t, filepath.Join(fx.root, "usr/lib/aic/previous/migrations"))
	if strings.Join(prev, ",") != "001.sql,999_old.sql" {
		t.Fatalf("previous migrations %v", prev)
	}
}

func TestUpgradeWaitsForVersionAndStopsOnFailure(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	fx.writeFile(t, filepath.Join(fx.stub, "version-fail"), "1")
	fx.writeFile(t, filepath.Join(fx.stub, "fail-after-start"), "1")
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade accepted a daemon that never answered")
	}
	if !strings.Contains(out, "rollback") {
		t.Fatalf("upgrade failure did not point to rollback: %s", out)
	}
	if _, err := os.Stat(filepath.Join(fx.stub, "aicd-stopped")); err != nil {
		t.Fatal("upgrade did not stop aicd after the version check failed")
	}
}

func TestRollbackRefusesIfServiceStaysActive(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	fx.writeFile(t, filepath.Join(fx.stub, "stay-active"), "1")
	aside := fx.asideDir(t)
	db := filepath.Join(fx.root, "var/lib/aic/platform/aic.db")
	if err := os.WriteFile(db, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback continued while aicd stayed active")
	}
	if !strings.Contains(out, "active") {
		t.Fatalf("active refusal: %s", out)
	}
	if _, err := os.Stat(db); err != nil {
		t.Fatal("rollback moved the database while aicd was still active")
	}
}

func TestUninstallRefusesIfServiceStaysActive(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeFile(t, filepath.Join(fx.stub, "stay-active"), "1")
	out, err := fx.run("install/uninstall.sh")
	if err == nil {
		t.Fatal("uninstall removed programs while a service stayed active")
	}
	if !strings.Contains(out, "active") {
		t.Fatalf("active refusal: %s", out)
	}
	if _, err := os.Stat(filepath.Join(fx.root, "usr/lib/aic/aicd")); err != nil {
		t.Fatal("uninstall removed aicd while the service stayed active")
	}
}

func TestRollbackRequiresAsideOnAnotherFilesystem(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	out, err := fx.run("install/rollback.sh", export, filepath.Join(fx.root, "aside"))
	if err == nil {
		t.Fatal("rollback accepted an aside directory on the storage filesystem")
	}
	if !strings.Contains(out, "filesystem") {
		t.Fatalf("filesystem refusal: %s", out)
	}
}

func TestRollbackRefusesExistingAsideDirectory(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	aside := fx.asideDir(t)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback overwrote an existing aside directory")
	}
	if !strings.Contains(out, "exists") {
		t.Fatalf("exists refusal: %s", out)
	}
}

func TestRollbackLeavesContainersWhenRestoreFails(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	fx.writeDocker(t, "stopped")
	fx.writeFile(t, filepath.Join(fx.stub, "restore-fail"), "1")
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err == nil {
		t.Fatal("rollback succeeded after restore failed")
	}
	if !strings.Contains(out, aside) {
		t.Fatalf("restore failure did not name the aside directory: %s", out)
	}
	if _, err := os.Stat(filepath.Join(fx.stub, "docker-removed")); err == nil {
		t.Fatal("rollback removed containers after restore failed")
	}
}

func TestRollbackRemovesContainersOnlyAfterRestore(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	fx.preparePrevious(t)
	fx.writeDocker(t, "stopped")
	aside := fx.asideDir(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(fx.stub, "restore-ran")); err != nil {
		t.Fatal("rollback did not run restore")
	}
	if _, err := os.Stat(filepath.Join(fx.stub, "docker-removed")); err != nil {
		t.Fatal("rollback did not remove labelled containers after restore")
	}
}

func migrationSet(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func (fx *fixture) writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) writeChecksums(t *testing.T, dir string) {
	t.Helper()
	var lines []string
	for _, name := range []string{"aicd", "aic", "aic-fw", "aic-sidecar", "aic-gateway", "aic-launcher", "aicd-start", "aic-gateway-start", "common.sh", "aic-fw-boot", "release"} {
		sum := sha256File(t, filepath.Join(dir, name))
		lines = append(lines, sum+"  "+name)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".sql") {
			sum := sha256File(t, filepath.Join(dir, "migrations", entry.Name()))
			lines = append(lines, sum+"  migrations/"+entry.Name())
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func (fx *fixture) preparePrevious(t *testing.T) {
	t.Helper()
	prev := filepath.Join(fx.root, "usr/lib/aic/previous")
	copyRelease(t, fx.release, prev)
	for _, name := range []string{"aicd-start", "aic-gateway-start", "common.sh", "aic-fw-boot"} {
		copyFile(t, filepath.Join(fx.repo, "install", name), filepath.Join(prev, name))
		if err := os.Chmod(filepath.Join(prev, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(t, filepath.Join(fx.release, "release"), filepath.Join(prev, "release"))
	copyFile(t, filepath.Join(fx.release, "SHA256SUMS"), filepath.Join(prev, "SHA256SUMS"))
}

func (fx *fixture) asideDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "aic-aside-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	_ = os.Remove(dir)
	return dir
}
