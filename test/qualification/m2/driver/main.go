// The M2 qualification driver checks a daemon restart through the CLI,
// concurrent admission, a killed write loop, and journal crash boundaries.
// It does not start a container.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "write-loop" {
		if err := writeLoop(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("m2 driver: pass")
}

func run() error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "aic-m2-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	db, err := store.Open(filepath.Join(dir, "aic.db"), filepath.Join(root, "migrations"))
	if err != nil {
		return err
	}
	if err := checkPragmas(db); err != nil {
		_ = db.Close()
		return err
	}
	svc := admission.New(db)
	ctx := context.Background()
	if err := checkDaemonRestart(filepath.Join(root, "migrations")); err != nil {
		_ = db.Close()
		return err
	}
	if err := checkConcurrent(ctx, svc); err != nil {
		_ = db.Close()
		return err
	}
	if err := checkJournalBoundaries(ctx, svc); err != nil {
		_ = db.Close()
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	return checkKilledWrite(root, dir)
}

func checkPragmas(db *store.DB) error {
	var mode string
	if err := db.SQL.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("journal_mode %s", mode)
	}
	var sync, fk, busy int
	if err := db.SQL.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
		return err
	}
	if sync != 2 {
		return fmt.Errorf("synchronous %d", sync)
	}
	if err := db.SQL.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		return err
	}
	if fk != 1 {
		return fmt.Errorf("foreign_keys %d", fk)
	}
	if err := db.SQL.QueryRow(`PRAGMA busy_timeout`).Scan(&busy); err != nil {
		return err
	}
	if busy != 5000 {
		return fmt.Errorf("busy_timeout %d", busy)
	}
	return nil
}

func checkDaemonRestart(migrations string) error {
	binDir, err := executableDir()
	if err != nil {
		return err
	}
	aicd := filepath.Join(binDir, "aicd")
	aicBin := filepath.Join(binDir, "aic")
	if _, err := os.Stat(aicd); err != nil {
		return fmt.Errorf("aicd must sit beside the driver: %w", err)
	}
	if _, err := os.Stat(aicBin); err != nil {
		return fmt.Errorf("aic must sit beside the driver: %w", err)
	}
	dir, err := os.MkdirTemp("", "aic-m2-restart-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "aic.sock")
	dbFile := filepath.Join(dir, "aic.db")
	proc, err := startAicd(aicd, aicBin, socket, dbFile, migrations)
	if err != nil {
		return err
	}
	workspaceID, err := aicID(aicBin, socket, "workspace", "create", "lab", "--idempotency-key", "restart-ws")
	if err != nil {
		stopAicd(proc)
		return err
	}
	projectID, err := aicID(aicBin, socket, "project", "create", "demo", "--workspace", workspaceID, "--idempotency-key", "restart-proj")
	if err != nil {
		stopAicd(proc)
		return err
	}
	envID, err := aicID(aicBin, socket, "env", "create", "box", "--project", projectID, "--idempotency-key", "restart-env")
	if err != nil {
		stopAicd(proc)
		return err
	}
	stopAicd(proc)
	proc, err = startAicd(aicd, aicBin, socket, dbFile, migrations)
	if err != nil {
		return err
	}
	defer stopAicd(proc)
	workspaces, err := aicOutput(aicBin, socket, "workspace", "list")
	if err != nil {
		return err
	}
	projects, err := aicOutput(aicBin, socket, "project", "list", "--workspace", workspaceID)
	if err != nil {
		return err
	}
	envs, err := aicOutput(aicBin, socket, "env", "list", "--project", projectID)
	if err != nil {
		return err
	}
	if !outputHasID(workspaces, workspaceID) || !outputHasID(projects, projectID) || !outputHasID(envs, envID) {
		return fmt.Errorf("restart lost rows workspace=%s project=%s env=%s", workspaceID, projectID, envID)
	}
	return nil
}

func executableDir() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

func extraAicdArgs(binDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(binDir, "aicd.args"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var args []string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if line != "" {
			args = append(args, line)
		}
	}
	return args, nil
}

func startAicd(bin, aicBin, socket, dbFile, migrations string) (*exec.Cmd, error) {
	_ = os.Remove(socket)
	extra, err := extraAicdArgs(filepath.Dir(bin))
	if err != nil {
		return nil, err
	}
	args := []string{"--socket", socket, "--db", dbFile, "--migrations", migrations}
	args = append(args, extra...)
	cmd := exec.Command(bin, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// The socket file appears before the API serves. Wait until aic answers.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socket); err == nil {
			if _, err := aicOutput(aicBin, socket, "version"); err == nil {
				return cmd, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	stopAicd(cmd)
	return nil, fmt.Errorf("aicd did not listen: %s", stderr.String())
}

func stopAicd(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
}

func aicID(bin, socket string, args ...string) (string, error) {
	out, err := aicOutput(bin, socket, args...)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	id, _, _ := strings.Cut(line, "\t")
	if id == "" {
		return "", fmt.Errorf("aic %s returned %q", strings.Join(args, " "), out)
	}
	return id, nil
}

func aicOutput(bin, socket string, args ...string) (string, error) {
	cmdArgs := append([]string{"--socket", socket}, args...)
	out, err := exec.Command(bin, cmdArgs...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("aic %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

func outputHasID(output, id string) bool {
	for _, line := range strings.Split(output, "\n") {
		got, _, _ := strings.Cut(line, "\t")
		if got == id {
			return true
		}
	}
	return false
}

func checkConcurrent(ctx context.Context, svc *admission.Service) error {
	ws, err := svc.CreateWorkspace(ctx, "cw", "lab")
	if err != nil {
		return err
	}
	project, err := svc.CreateProject(ctx, "cp", ws.ID, "proj")
	if err != nil {
		return err
	}
	env, err := svc.CreateEnvironment(ctx, "ce", project.ID, "env")
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := svc.SubmitJob(ctx, fmt.Sprintf("job-%d", i), env.ID, nil, 0)
			if err == nil {
				mu.Lock()
				accepted++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if accepted != 1 {
		return fmt.Errorf("concurrent admission accepted %d jobs", accepted)
	}
	return nil
}

func checkJournalBoundaries(ctx context.Context, svc *admission.Service) error {
	for i, name := range []string{"after_intent_commit", "after_executing_commit", "after_effect_before_observe", "after_observe_commit"} {
		key := fmt.Sprintf("boundary-%d", i)
		if err := os.Setenv("AIC_FAILPOINT", name); err != nil {
			return err
		}
		_, err := svc.CreateWorkspace(ctx, key, "boundary")
		if !errors.Is(err, journal.ErrCrashed) {
			return fmt.Errorf("%s: got %v", name, err)
		}
		if err := os.Unsetenv("AIC_FAILPOINT"); err != nil {
			return err
		}
		row, err := svc.CreateWorkspace(ctx, key, "boundary")
		if err != nil {
			return fmt.Errorf("%s resume: %w", name, err)
		}
		if row.Name != "boundary" {
			return fmt.Errorf("%s resumed %s", name, row.Name)
		}
	}
	return nil
}

func checkKilledWrite(root, dir string) error {
	path := filepath.Join(dir, "kill.db")
	cmd := exec.Command(os.Args[0], "write-loop", path, filepath.Join(root, "migrations"))
	if err := cmd.Start(); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Kill(); err != nil {
		return err
	}
	_, _ = cmd.Process.Wait()
	db, err := store.Open(path, filepath.Join(root, "migrations"))
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err := db.SQL.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("integrity_check %s", integrity)
	}
	var fk string
	err = db.SQL.QueryRow(`PRAGMA foreign_key_check`).Scan(&fk)
	if err != sql.ErrNoRows {
		return fmt.Errorf("foreign_key_check: %v %s", err, fk)
	}
	return nil
}

func writeLoop(path, migrations string) error {
	db, err := store.Open(path, migrations)
	if err != nil {
		return err
	}
	for i := 0; ; i++ {
		if _, err := db.SQL.Exec(`INSERT INTO workspaces (id, name, created_at) VALUES (?, ?, ?)`,
			fmt.Sprintf("w%d", i), "loop", "2026-11-30T00:00:00Z"); err != nil {
			return err
		}
	}
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found")
		}
		dir = parent
	}
}
