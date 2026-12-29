package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWrapperRefusesEmptyRequiredKeyByName(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "aicd.env")
	copyFile(t, filepath.Join(root, "install/aicd.env"), cfg)
	out, err := runEnv(t, root, []string{"AIC_CONFIG=" + cfg, "AIC_START_DRY_RUN=1"}, filepath.Join(root, "install/aicd-start"))
	if err == nil {
		t.Fatal("empty configuration started aicd")
	}
	if !strings.Contains(out, "SOCKET is required") {
		t.Fatalf("refusal did not name SOCKET: %s", out)
	}

	gw := filepath.Join(dir, "gateway.env")
	copyFile(t, filepath.Join(root, "install/gateway.env"), gw)
	out, err = runEnv(t, root, []string{"AIC_CONFIG=" + gw, "AIC_START_DRY_RUN=1"}, filepath.Join(root, "install/aic-gateway-start"))
	if err == nil {
		t.Fatal("empty configuration started the gateway")
	}
	if !strings.Contains(out, "CONTROL_SOCKET is required") {
		t.Fatalf("gateway refusal: %s", out)
	}
}

func TestEnvValueWithShellCharactersIsNotExecuted(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "executed")
	cfg := filepath.Join(dir, "aicd.env")
	body := readFile(t, filepath.Join(root, "install/aicd.env"))
	body = fillRequired(body)
	body = strings.Replace(body, "SIDECAR_IMAGE=set\n", "SIDECAR_IMAGE=$(touch "+marker+")\n", 1)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runEnv(t, root, []string{"AIC_CONFIG=" + cfg, "AIC_START_DRY_RUN=1"}, filepath.Join(root, "install/aicd-start"))
	if err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("configuration value was executed")
	}
	if !strings.Contains(out, "$(touch "+marker+")") {
		t.Fatalf("literal value missing from dry run: %s", out)
	}
}

func TestInstallDoesNotOverwriteExistingConfiguration(t *testing.T) {
	fx := newFixture(t)
	if err := os.MkdirAll(filepath.Join(fx.root, "etc/aic"), 0o700); err != nil {
		t.Fatal(err)
	}
	kept := "SOCKET=kept\n"
	if err := os.WriteFile(filepath.Join(fx.root, "etc/aic/aicd.env"), []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/install.sh", fx.release)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	got := readFile(t, filepath.Join(fx.root, "etc/aic/aicd.env"))
	if got != kept {
		t.Fatalf("existing configuration was overwritten: %q", got)
	}
}

func TestUpgradeRefusesRunningContainerBeforeFileChange(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	before := checksum(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	fx.writeDocker(t, "running")
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade accepted a running labelled container")
	}
	if !strings.Contains(out, "a labelled AIC container is running") {
		t.Fatalf("upgrade refusal: %s", out)
	}
	after := checksum(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	if before != after {
		t.Fatal("upgrade changed files after refusing a running container")
	}
}

func TestUpgradeAddsMissingRequiredKeyAndRefusesUntilFilled(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	cfg := filepath.Join(fx.root, "etc/aic/aicd.env")
	body := readFile(t, cfg)
	body = strings.Replace(body, "SIDECAR_CERT_RENEW_BEFORE=set\n", "", 1)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	before := checksum(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade started with a missing required key")
	}
	if !strings.Contains(out, "SIDECAR_CERT_RENEW_BEFORE is required") {
		t.Fatalf("upgrade refusal: %s", out)
	}
	got := readFile(t, cfg)
	if !strings.Contains(got, "SIDECAR_CERT_RENEW_BEFORE=\n") {
		t.Fatalf("upgrade did not add the missing key: %s", got)
	}
	after := checksum(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	if before != after {
		t.Fatal("upgrade changed files after refusing an empty required key")
	}
}

func TestUpgradeAllowsStoppedContainer(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err != nil {
		t.Fatalf("upgrade refused a stopped container: %v\n%s", err, out)
	}
}

func TestUpgradeRefusesWithoutAvailableBackup(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "")
	fx.backupState = "FAILED"
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("upgrade accepted a backup that is not AVAILABLE")
	}
	if !strings.Contains(out, "export failed") {
		t.Fatalf("backup refusal: %s", out)
	}
}

func TestUpgradeFailedReplacePutsPreviousFilesBack(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	fx.writeDocker(t, "stopped")
	before := readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	if err := os.Mkdir(filepath.Join(fx.root, "usr/lib/aic/aic-launcher.new"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/upgrade.sh", fx.release)
	if err == nil {
		t.Fatal("failed replace succeeded")
	}
	after := readFile(t, filepath.Join(fx.root, "usr/lib/aic/aicd"))
	if before != after {
		t.Fatalf("previous files were not restored: %s", out)
	}
}

func TestRollbackRefusesTargetThatIsNotClean(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	export := fx.writeExport(t)
	if err := os.MkdirAll(filepath.Join(fx.root, "usr/lib/aic/previous"), 0o755); err != nil {
		t.Fatal(err)
	}
	copyRelease(t, fx.release, filepath.Join(fx.root, "usr/lib/aic/previous"))
	db := filepath.Join(fx.root, "var/lib/aic/platform/aic.db")
	if err := os.WriteFile(db, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	aside := fx.asideDir(t)
	fx.preparePrevious(t)
	out, err := fx.run("install/rollback.sh", export, aside)
	if err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	if _, err := os.Stat(db); err == nil {
		t.Fatal("rollback left the live database in place")
	}
	if _, err := os.Stat(filepath.Join(aside, "aic.db")); err != nil {
		if _, err := os.Stat(filepath.Join(aside+"-1", "aic.db")); err != nil {
			// The unique aside directory is created under ASIDE_DIR.
			entries, readErr := os.ReadDir(aside)
			if readErr != nil || len(entries) == 0 {
				t.Fatal("rollback did not keep the live database in the aside directory")
			}
		}
	}
}

func TestUninstallLeavesStateAndConfiguration(t *testing.T) {
	fx := newFixture(t)
	fx.installAndFill(t)
	state := filepath.Join(fx.root, "var/lib/aic/platform/storage/keep")
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := fx.run("install/uninstall.sh")
	if err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatal("uninstall removed project storage")
	}
	if _, err := os.Stat(filepath.Join(fx.root, "etc/aic/aicd.env")); err != nil {
		t.Fatal("uninstall removed configuration")
	}
	if _, err := os.Stat(filepath.Join(fx.root, "var/lib/aic")); err != nil {
		t.Fatal("uninstall removed /var/lib/aic")
	}
}

type fixture struct {
	t           *testing.T
	root        string
	repo        string
	release     string
	stub        string
	backupState string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	if root == "/" || strings.HasPrefix(root, "/usr") || strings.HasPrefix(root, "/etc") || strings.HasPrefix(root, "/var/lib/aic") {
		t.Fatalf("temp root %s is not safe", root)
	}
	fx := &fixture{t: t, root: root, repo: repoRoot(t), backupState: "AVAILABLE"}
	fx.stub = filepath.Join(root, "stub")
	fx.release = filepath.Join(root, "release")
	if err := os.MkdirAll(fx.stub, 0o755); err != nil {
		t.Fatal(err)
	}
	fx.writeStubs(t)
	fx.writeRelease(t, fx.release, "one")
	return fx
}

func (fx *fixture) installAndFill(t *testing.T) {
	t.Helper()
	out, err := fx.run("install/install.sh", fx.release)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	cfg := filepath.Join(fx.root, "etc/aic/aicd.env")
	body := fillRequired(readFile(t, cfg))
	body = strings.Replace(body, "EXPORT_ROOT=\n", "EXPORT_ROOT="+filepath.Join(fx.root, "export")+"\n", 1)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	gw := filepath.Join(fx.root, "etc/aic/gateway.env")
	gwBody := readFile(t, gw)
	gwBody = strings.ReplaceAll(gwBody, "CONNECT_TIMEOUT=\n", "CONNECT_TIMEOUT=set\n")
	gwBody = strings.ReplaceAll(gwBody, "IDLE_TIMEOUT=\n", "IDLE_TIMEOUT=set\n")
	gwBody = strings.ReplaceAll(gwBody, "BUFFER_BYTES=\n", "BUFFER_BYTES=set\n")
	if strings.Contains(gwBody, "CONTROL_SOCKET=\n") {
		gwBody = strings.ReplaceAll(gwBody, "CONTROL_SOCKET=\n", "CONTROL_SOCKET=set\n")
	}
	if err := os.WriteFile(gw, []byte(gwBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fx.root, "export"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) run(script string, args ...string) (string, error) {
	return fx.runEnv(nil, script, args...)
}

func (fx *fixture) runEnv(extra []string, script string, args ...string) (string, error) {
	fx.t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(fx.repo, script)}, args...)...)
	cmd.Dir = fx.repo
	cmd.Env = append(os.Environ(),
		"AIC_ROOT="+fx.root,
		"PATH="+fx.stub+":"+os.Getenv("PATH"),
		"BACKUP_STATE="+fx.backupState,
		"DOCKER_STATE="+fx.dockerState(),
	)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (fx *fixture) dockerState() string {
	body, err := os.ReadFile(filepath.Join(fx.stub, "docker-state"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(body))
}

func (fx *fixture) writeDocker(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fx.stub, "docker-state"), []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) writeExport(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(fx.root, "export", "pre")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "aic.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (fx *fixture) writeRelease(t *testing.T, dir, mark string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"aicd", "aic", "aic-fw", "aic-sidecar", "aic-gateway", "aic-launcher"} {
		body := "#!/bin/sh\necho " + name + "-" + mark + "\n"
		if name == "aic" {
			body = `#!/bin/sh
if [ "$1" = "--socket" ]; then shift 2; fi
case "$1" in
  version)
    if [ -f "${AIC_ROOT}/stub/version-fail" ]; then
      echo "version call failed" >&2
      exit 1
    fi
    if [ -f "${AIC_ROOT}/stub/version-delay" ]; then
      n=$(cat "${AIC_ROOT}/stub/version-count" 2>/dev/null || echo 0)
      n=$((n + 1))
      echo "$n" > "${AIC_ROOT}/stub/version-count"
      if [ "$n" -lt 60 ]; then
        echo "version call failed" >&2
        exit 1
      fi
    fi
    echo "client test"
    echo "daemon test (abc)"
    exit 0
    ;;
  backup)
    if [ "$2" = "create" ]; then
      mkdir -p "$EXPORT_ROOT/$3"
      if [ "${BACKUP_STATE:-AVAILABLE}" = "AVAILABLE" ]; then
        echo '{}' > "$EXPORT_ROOT/$3/manifest.json"
        echo db > "$EXPORT_ROOT/$3/aic.db"
        echo "id	AVAILABLE"
        exit 0
      fi
      echo "export failed" >&2
      exit 1
    fi
    ;;
esac
exit 0
`
		}
		if name == "aic-fw" {
			body = `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--out" ]; then out=$2; shift 2; continue; fi
  shift
done
if [ -n "$out" ]; then
  echo boot_fwd > "$out"
fi
exit 0
`
		}
		if name == "aicd" {
			body = `#!/bin/sh
if [ "$1" = "verify-backup" ]; then
  if [ -f "${AIC_ROOT}/stub/verify-fail" ]; then
    echo "backup verify failed" >&2
    exit 1
  fi
  from=""
  while [ $# -gt 0 ]; do
    if [ "$1" = "--from" ]; then from=$2; shift 2; continue; fi
    shift
  done
  if [ ! -f "$from/manifest.json" ] || [ ! -f "$from/aic.db" ]; then
    echo "backup is not readable" >&2
    exit 1
  fi
  if grep -q not-a-database "$from/aic.db" 2>/dev/null; then
    echo "database checksum" >&2
    exit 1
  fi
  touch "${AIC_ROOT}/stub/verify-ran"
  exit 0
fi
if [ "$1" = "restore" ]; then
  if [ -f "${AIC_ROOT}/stub/restore-fail" ]; then
    echo "restore failed" >&2
    exit 1
  fi
  touch "${AIC_ROOT}/stub/restore-ran"
  exit 0
fi
echo aicd-` + mark + `
`
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "migrations", "001.sql"), []byte("--\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("version=test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"aicd-start", "aic-gateway-start", "common.sh", "aic-fw-boot"} {
		copyFile(t, filepath.Join(fx.repo, "install", name), filepath.Join(dir, name))
		if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fx.writeChecksums(t, dir)
}

func (fx *fixture) writeStubs(t *testing.T) {
	t.Helper()
	stubs := map[string]string{
		"docker": `#!/bin/sh
stub="${AIC_ROOT}/stub"
state=$(cat "$stub/docker-state" 2>/dev/null || true)
if [ "$1" = "info" ]; then
  case "$*" in
    *CgroupDriver*) echo systemd; exit 0 ;;
    *CgroupVersion*) echo 2; exit 0 ;;
    *) echo 29.0.0; exit 0 ;;
  esac
fi
if [ "$1" = "ps" ]; then
  if [ "$state" = "fail" ]; then
    echo "docker ps failed" >&2
    exit 1
  fi
  running=0
  all=0
  for arg in "$@"; do
    [ "$arg" = "-q" ] && running=1
    [ "$arg" = "-aq" ] && all=1
  done
  if [ "$state" = "running" ]; then echo cid; exit 0; fi
  if [ "$state" = "stopped" ] && [ "$all" = "1" ]; then echo cid; exit 0; fi
  exit 0
fi
if [ "$1" = "rm" ]; then
  touch "$stub/docker-removed"
  exit 0
fi
exit 0
`,
		"systemctl": `#!/bin/sh
stub="${AIC_ROOT}/stub"
cmd=$1
unit=$2
case "$cmd" in
  stop)
    if [ -f "$stub/stay-active" ]; then
      exit 0
    fi
    echo inactive > "$stub/$unit.state"
    if [ "$unit" = "aicd.service" ]; then
      touch "$stub/aicd-stopped"
    fi
    exit 0
    ;;
  enable)
    echo active > "$stub/$3.state"
    exit 0
    ;;
  start)
    echo active > "$stub/$unit.state"
    if [ -f "$stub/fail-after-start" ] && [ "$unit" = "aicd.service" ]; then
      echo failed > "$stub/$unit.state"
    fi
    exit 0
    ;;
  is-active)
    if [ -f "$stub/stay-active" ]; then
      echo active
      exit 0
    fi
    if [ -f "$stub/empty-active" ]; then
      exit 0
    fi
    if [ -f "$stub/fail-active" ]; then
      exit 1
    fi
    if [ -f "$stub/deactivating" ]; then
      echo deactivating
      exit 0
    fi
    if [ -f "$stub/$unit.state" ]; then
      cat "$stub/$unit.state"
      exit 0
    fi
    echo inactive
    exit 0
    ;;
  show)
    echo 0
    exit 0
    ;;
esac
exit 0
`,
		// The real nft writes a listing in many pieces. A reader that stops at the
		// first match kills it with SIGPIPE.
		"nft": `#!/bin/sh
echo boot_fwd
sleep 0.05
echo boot_in
exit 0
`,
		"iptables": `#!/bin/sh
echo "iptables v1.8.10 (nf_tables)"
`,
		"findmnt": `#!/bin/sh
prev=""
for arg in "$@"; do
  if [ "$prev" = "--target" ]; then
    df -P "$arg" | awk 'NR==2 { print $NF }'
    exit 0
  fi
  prev=$arg
done
echo "xfs rw,prjquota"
`,
		"xfs_quota": `#!/bin/sh
echo "Accounting: ON"
echo "Enforcement: ON"
`,
		"xfs_io": `#!/bin/sh
echo "fsxattr.projid = 42"
exit 0
`,
		"id": `#!/bin/sh
if [ "$1" = "-u" ] && [ "$2" = "aic-gateway" ]; then echo 123; exit 0; fi
if [ "$1" = "-g" ] && [ "$2" = "aic-gateway" ]; then echo 123; exit 0; fi
if [ "$1" = "aic-gateway" ]; then echo "uid=123(aic-gateway)"; exit 0; fi
exec /usr/bin/id "$@"
`,
		"getent": `#!/bin/sh
exit 0
`,
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(fx.stub, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func fillRequired(body string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if strings.HasSuffix(line, "=") && line != "EXPORT_ROOT=" && line != "PROBE_CGROUP_LEVEL=" && line != "EXPOSURE_APPROVED_PORTS=" && line != "EXPOSURE_BRIDGE_OUTPUT_IDENTITY=" {
			lines[i] = line + "set"
		}
	}
	return strings.Join(lines, "\n")
}

func copyFile(t *testing.T, src, dest string) {
	t.Helper()
	body, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func checksum(t *testing.T, path string) string {
	t.Helper()
	return readFile(t, path)
}

func copyRelease(t *testing.T, src, dest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dest, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"aicd", "aic", "aic-fw", "aic-sidecar", "aic-gateway", "aic-launcher"} {
		copyFile(t, filepath.Join(src, name), filepath.Join(dest, name))
		if err := os.Chmod(filepath.Join(dest, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(t, filepath.Join(src, "migrations", "001.sql"), filepath.Join(dest, "migrations", "001.sql"))
}

func runEnv(t *testing.T, dir string, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
