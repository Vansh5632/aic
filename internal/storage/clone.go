package storage

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// metadataAddress is the cloud instance metadata address. It is rejected on
// its own so a later Go release that stopped treating 169.254.0.0/16 as
// link-local would still refuse it.
var metadataAddress = net.IPv4(169, 254, 169, 254).To4()

// AllowedCloneURL accepts an https or git URL with a host and no credentials
// whose addresses are global unicast. A literal is classified directly. A name
// is resolved with net.LookupIP, and a lookup failure is rejected. The check
// runs before git and does not cover a DNS answer that changes afterward.
func AllowedCloneURL(raw string) error {
	return allowedCloneURL(raw, net.LookupIP)
}

// allowedCloneURL is AllowedCloneURL with a substitutable lookup so tests can
// fail closed without network access. A nil lookup uses net.LookupIP. It does
// not skip the address check.
func allowedCloneURL(raw string, lookup func(host string) ([]net.IP, error)) error {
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
	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("%w: clone URL has no host", ErrDefinitive)
	}
	if ip := net.ParseIP(host); ip != nil {
		if cloneIPRejected(ip) {
			return fmt.Errorf("%w: clone URL host is not a global unicast address", ErrDefinitive)
		}
		return nil
	}
	if lookup == nil {
		lookup = net.LookupIP
	}
	addrs, err := lookup(host)
	if err != nil {
		return fmt.Errorf("%w: clone URL host lookup failed: %s", ErrDefinitive, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: clone URL host resolved to no addresses", ErrDefinitive)
	}
	for _, ip := range addrs {
		if cloneIPRejected(ip) {
			return fmt.Errorf("%w: clone URL host is not a global unicast address", ErrDefinitive)
		}
	}
	return nil
}

// cloneIPRejected reports addresses that are not global unicast. IPv4-mapped
// IPv6 is classified as the 4-byte address.
func cloneIPRejected(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.Equal(metadataAddress) {
		return true
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() ||
		ip.IsMulticast()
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
	// Not TMPDIR: the job uid must be able to reach this directory.
	home, err := os.MkdirTemp("/tmp", "aic-git-home-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	if uid == uint32(os.Getuid()) && gid == uint32(os.Getgid()) {
		return execGitClone(ctx, raw, dest, home, nil)
	}
	// The storage root is 0700 and owned by aicd, so the job uid cannot reach
	// dest by path. Git sees only the empty payload directory, bound inside
	// home in a mount namespace that ends with this thread.
	if err := os.Mkdir(dest, 0o755); err != nil {
		return err
	}
	view := filepath.Join(home, "payload")
	if err := os.Mkdir(view, 0o700); err != nil {
		return err
	}
	for _, dir := range []string{dest, home} {
		if err := os.Chown(dir, int(uid), int(gid)); err != nil {
			return err
		}
	}
	done := make(chan error, 1)
	go func() {
		// The thread is not unlocked, so the runtime discards it and its namespace.
		runtime.LockOSThread()
		done <- func() error {
			if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
				return fmt.Errorf("clone mount namespace: %w", err)
			}
			if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
				return fmt.Errorf("private mounts: %w", err)
			}
			if err := unix.Mount(dest, view, "", unix.MS_BIND, ""); err != nil {
				return fmt.Errorf("bind clone payload: %w", err)
			}
			return execGitClone(ctx, raw, view, home, &syscall.Credential{Uid: uid, Gid: gid})
		}()
	}()
	return <-done
}

func execGitClone(ctx context.Context, raw, dest, home string, cred *syscall.Credential) error {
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
	cmd.Dir = home
	if cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}
