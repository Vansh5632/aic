package storage

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// AllowedCloneURL accepts an https or git URL with a host and no credentials.
func AllowedCloneURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	if parsed.User != nil {
		return fmt.Errorf("%w: clone URL contains credentials", ErrDefinitive)
	}
	switch parsed.Scheme {
	case "https", "git":
	default:
		return fmt.Errorf("%w: only https and git clone URLs are accepted", ErrDefinitive)
	}
	if parsed.Host == "" {
		return fmt.Errorf("%w: clone URL has no host", ErrDefinitive)
	}
	return nil
}

// CloneConfig is the anonymous clone command.
type CloneConfig struct {
	Timeout time.Duration
	UID     uint32
	GID     uint32
	// Run overrides the git command in tests.
	Run func(ctx context.Context, url, dest string) error
}

// Clone clones url into dest. dest must not already exist.
func (c CloneConfig) Clone(ctx context.Context, raw, dest string) error {
	if err := AllowedCloneURL(raw); err != nil {
		return err
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("%w: git clone timeout is required", ErrDefinitive)
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	var runErr error
	if c.Run != nil {
		runErr = c.Run(ctx, raw, dest)
	} else {
		runErr = runGitClone(ctx, raw, dest, c.UID, c.GID)
	}
	if runErr != nil {
		return fmt.Errorf("%w: %s", ErrDefinitive, runErr)
	}
	alternates := filepath.Join(dest, ".git", "objects", "info", "alternates")
	if _, err := os.Lstat(alternates); err == nil {
		return fmt.Errorf("%w: clone uses object alternates", ErrDefinitive)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrDefinitive, err)
	}
	return nil
}

func runGitClone(ctx context.Context, raw, dest string, uid, gid uint32) error {
	home, err := os.MkdirTemp("", "aic-git-home-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git",
		"-c", "protocol.file.allow=never",
		"-c", "protocol.ssh.allow=never",
		"-c", "protocol.http.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "protocol.git.allow=always",
		"clone", "--no-hardlinks", "--no-recurse-submodules", "--", raw, dest,
	)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}
	if uid != uint32(os.Getuid()) || gid != uint32(os.Getgid()) {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid}}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}
