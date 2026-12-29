package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// quotaStub keeps one project's limits the way xfs_quota shows them: report
// prints 1 KiB blocks, limit takes bytes unless it has a suffix.
const quotaStub = `#!/bin/sh
stub="${AIC_ROOT}/stub"
echo "$@" >> "$stub/xfs_quota.log"
[ -f "$stub/limits" ] || echo "65536 10000 8 1" > "$stub/limits"
read -r blocks inodes bused iused < "$stub/limits"
case "$*" in
  *report*)
    [ -f "$stub/report-fail" ] && exit 1
    case "$*" in
      *" -b"*) echo "#42 $bused 0 $blocks 00 [--------]" ;;
      *) echo "#42 $iused 0 $inodes 00 [--------]" ;;
    esac ;;
  *"project -s"*)
    dir=$(echo "$*" | sed 's/.*-p \([^ ]*\) .*/\1/')
    echo "entries when project was set: $(ls -A "$dir" | wc -l)" >> "$stub/xfs_quota.log" ;;
  *bhard=0*)
    [ -f "$stub/clear-fail" ] && exit 1
    echo "0 0 0 0" > "$stub/limits" ;;
  *limit*)
    b=$(echo "$*" | sed 's/.*bhard=\([0-9]*\)\(k*\).*/\1 \2/')
    set -- $b $(echo "$*" | sed 's/.*ihard=\([0-9]*\).*/\1/')
    if [ "$2" = k ]; then echo "$1 $3 8 1"; else echo "$(($1 / 1024)) $2 8 1"; fi > "$stub/limits" ;;
esac
`

func rollbackFixture(t *testing.T) (fx *fixture, live liveState, export, aside string) {
	t.Helper()
	fx = newFixture(t)
	fx.installAndFill(t)
	export = fx.writeExport(t)
	fx.preparePrevious(t)
	live = seedLiveState(t, fx)
	fx.writeStub(t, "xfs_quota", quotaStub)
	return fx, live, export, fx.asideDir(t)
}

func TestUndoAfterStorageWasRemovedRestoresDataAndLimits(t *testing.T) {
	fx, live, export, aside := rollbackFixture(t)
	fx.writeFile(t, filepath.Join(fx.stub, "clear-fail"), "1")
	if out, err := fx.run("install/rollback.sh", export, aside); err == nil {
		t.Fatalf("rollback succeeded: %s", out)
	}
	if out, err := fx.run("install/rollback-undo.sh", aside); err != nil {
		t.Fatalf("undo: %v\n%s", err, out)
	}
	assertLiveState(t, live)
	if got := strings.TrimSpace(readFile(t, filepath.Join(fx.stub, "limits"))); got != "65536 10000 8 1" {
		t.Fatalf("limits after undo = %q", got)
	}
	// Set on the empty directory, so every copied entry inherits the id.
	if log := readFile(t, filepath.Join(fx.stub, "xfs_quota.log")); !strings.Contains(log, "entries when project was set: 0\n") {
		t.Fatalf("project id was not set before the copy: %s", log)
	}
}

func TestUndoRefusesAnUnfinishedAsideCopy(t *testing.T) {
	fx, live, _, aside := rollbackFixture(t)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		t.Fatal(err)
	}
	fx.writeFile(t, filepath.Join(aside, "aic.db"), "partial")
	if out, err := fx.run("install/rollback-undo.sh", aside); err == nil {
		t.Errorf("undo accepted an unfinished aside copy: %s", out)
	}
	assertLiveState(t, live)
}

func TestUndoRefusesWithARunningContainer(t *testing.T) {
	fx, live, export, aside := rollbackFixture(t)
	fx.writeFile(t, filepath.Join(fx.stub, "restore-fail"), "1")
	if out, err := fx.run("install/rollback.sh", export, aside); err == nil {
		t.Fatalf("rollback succeeded: %s", out)
	}
	fx.writeDocker(t, "running")
	if out, err := fx.run("install/rollback-undo.sh", aside); err == nil {
		t.Fatalf("undo ran with a container running: %s", out)
	}
	fx.writeDocker(t, "")
	if out, err := fx.run("install/rollback-undo.sh", aside); err != nil {
		t.Fatalf("undo: %v\n%s", err, out)
	}
	assertLiveState(t, live)
}

func TestUndoRestoresTheProgramsToo(t *testing.T) {
	fx, live, export, aside := rollbackFixture(t)
	prevAic := filepath.Join(fx.root, "usr/lib/aic/previous/aic")
	fx.writeFile(t, prevAic, readFile(t, prevAic)+"# older\n")
	before := snapshotLivePrograms(t, fx)
	systemctl := readFile(t, filepath.Join(fx.stub, "systemctl"))
	fx.writeStub(t, "systemctl", "#!/bin/sh\n[ \"$1\" = start ] && exit 1\n"+systemctl)
	if out, err := fx.run("install/rollback.sh", export, aside); err == nil {
		t.Fatalf("rollback succeeded: %s", out)
	}
	if out, err := fx.run("install/rollback-undo.sh", aside); err != nil {
		t.Fatalf("undo: %v\n%s", err, out)
	}
	assertLiveState(t, live)
	assertProgramSnapshot(t, fx, before)
}

func TestRollbackUnreadableQuotaReportLeavesOriginals(t *testing.T) {
	fx, live, export, aside := rollbackFixture(t)
	fx.writeFile(t, filepath.Join(fx.stub, "report-fail"), "1")
	if out, err := fx.run("install/rollback.sh", export, aside); err == nil {
		t.Errorf("rollback accepted an unreadable quota report: %s", out)
	}
	assertLiveState(t, live)
}

func TestRollbackRefusesAnExportInsideTheStorageRoot(t *testing.T) {
	fx, live, export, aside := rollbackFixture(t)
	inside := filepath.Join(live.storage, "export")
	if err := os.Rename(export, inside); err != nil {
		t.Fatal(err)
	}
	if out, err := fx.run("install/rollback.sh", inside, aside); err == nil {
		t.Errorf("rollback accepted an export that it would delete: %s", out)
	}
	assertLiveState(t, live)
}
