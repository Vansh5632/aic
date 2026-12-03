package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	supervisorv1 "github.com/vansh5632/aic/gen/go/supervisor/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/api"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/buildinfo"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/supervisor"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func main() {
	socketPath := flag.String("socket", "/run/aic/aicd.sock", "Unix socket to listen on")
	dbPath := flag.String("db", "/var/lib/aic/aic.db", "SQLite database path")
	migrationsDir := flag.String("migrations", "migrations", "Directory of SQL migrations")
	launcherPath := flag.String("launcher", "", "Host path of the static aic-launcher binary")
	jobCancel := flag.Duration("job-cancel-grace", 0, "Grace before a canceled job is killed")
	runtimeStop := flag.Duration("runtime-stop-grace", 0, "Grace before a runtime is killed")
	verify := flag.Duration("termination-verify", 0, "How long to wait for a verified termination")
	jobUID := flag.Uint("job-uid", 0, "User id for a managed job")
	jobGID := flag.Uint("job-gid", 0, "Group id for a managed job")
	sidecarPath := flag.String("sidecar", "", "Host path of the static aic-sidecar binary")
	sidecarImage := flag.String("sidecar-image", "", "Local image the sidecar container uses")
	sidecarCPU := flag.Int64("sidecar-cpu-millis", 0, "Sidecar CPU limit in milli-CPU")
	sidecarMemory := flag.Int64("sidecar-memory-bytes", 0, "Sidecar memory limit in bytes")
	sidecarPids := flag.Int64("sidecar-pids", 0, "Sidecar process limit")
	sidecarRedial := flag.Duration("sidecar-redial", 0, "Delay before a sidecar dials again")
	certLifetime := flag.Duration("sidecar-cert-lifetime", 0, "Validity of one generation certificate")
	controlPort := flag.Int("control-port", 0, "Port of the broker control listener")
	caDir := flag.String("ca-dir", "", "Directory of the host certificate authority")
	storageRoot := flag.String("storage-root", "", "Host directory that holds project storage")
	importRoot := flag.String("import-root", "", "Host directory directory imports may copy from")
	gitTimeout := flag.Duration("git-clone-timeout", 0, "Time limit for one anonymous git clone")
	remapUser := flag.String("remap-user", "", "Subordinate user, or none")
	uidBase := flag.Uint("project-uid-base", 0, "First container user id allocated to a project")
	gidBase := flag.Uint("project-gid-base", 0, "First container group id allocated to a project")
	idCount := flag.Uint("project-id-count", 0, "How many container user and group ids may be allocated")
	flag.Parse()
	if err := requireFlags(
		"launcher", "job-cancel-grace", "runtime-stop-grace", "termination-verify", "job-uid", "job-gid",
		"sidecar", "sidecar-image", "sidecar-cpu-millis", "sidecar-memory-bytes", "sidecar-pids",
		"sidecar-redial", "sidecar-cert-lifetime", "control-port", "ca-dir",
		"storage-root", "import-root", "git-clone-timeout", "remap-user",
		"project-uid-base", "project-gid-base", "project-id-count",
	); err != nil {
		log.Fatal(err)
	}
	if err := run(daemonConfig{
		Socket: *socketPath, DB: *dbPath, Migrations: *migrationsDir, CADir: *caDir,
		CertLifetime: *certLifetime, ControlPort: *controlPort,
		StorageRoot: *storageRoot, ImportRoot: *importRoot, GitTimeout: *gitTimeout,
		RemapUser: *remapUser, UIDBase: uint32(*uidBase), GIDBase: uint32(*gidBase), IDCount: uint32(*idCount),
		Policy: journal.Policy{
			JobCancel: *jobCancel, RuntimeStop: *runtimeStop, Verify: *verify,
			UID: uint32(*jobUID), GID: uint32(*jobGID), LauncherPath: *launcherPath,
			SidecarPath: *sidecarPath, SidecarImage: *sidecarImage,
			SidecarCPU: *sidecarCPU, SidecarMemory: *sidecarMemory, SidecarPids: *sidecarPids,
			SidecarRedial: *sidecarRedial,
		},
	}); err != nil {
		log.Fatal(err)
	}
}

type daemonConfig struct {
	Socket       string
	DB           string
	Migrations   string
	CADir        string
	CertLifetime time.Duration
	ControlPort  int
	Policy       journal.Policy
	StorageRoot  string
	ImportRoot   string
	GitTimeout   time.Duration
	RemapUser    string
	UIDBase      uint32
	GIDBase      uint32
	IDCount      uint32
}

func requireFlags(names ...string) error {
	seen := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	for _, name := range names {
		if !seen[name] {
			return fmt.Errorf("%s is required", name)
		}
	}
	return nil
}

func run(cfg daemonConfig) error {
	socketPath := cfg.Socket
	if socketPath == "" {
		return errors.New("socket path is empty")
	}
	if cfg.CertLifetime <= 0 || cfg.ControlPort <= 0 || cfg.Policy.SidecarRedial <= 0 || cfg.Policy.SidecarCPU <= 0 || cfg.Policy.SidecarMemory <= 0 || cfg.Policy.SidecarPids <= 0 {
		return errors.New("sidecar limits, redial, certificate lifetime, and control port are required")
	}
	if cfg.GitTimeout <= 0 || cfg.UIDBase < 1 || cfg.GIDBase < 1 || cfg.IDCount < 1 {
		return errors.New("git clone timeout, project uid base, project gid base, and project id count are required")
	}
	remap, err := loadRemap(cfg.RemapUser)
	if err != nil {
		return err
	}
	if err := storage.PrepareRoots(cfg.StorageRoot, cfg.ImportRoot); err != nil {
		return err
	}
	if err := prepareSocket(socketPath); err != nil {
		return err
	}

	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		_ = lis.Close()
		return fmt.Errorf("chmod socket: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfg.DB), 0o750); err != nil {
		_ = lis.Close()
		return fmt.Errorf("create database directory: %w", err)
	}
	db, err := store.Open(cfg.DB, cfg.Migrations)
	if err != nil {
		_ = lis.Close()
		return err
	}
	defer db.Close()
	catalog := admission.New(db)
	catalog.Durations = admission.Durations{JobCancel: cfg.Policy.JobCancel, RuntimeStop: cfg.Policy.RuntimeStop, Verify: cfg.Policy.Verify}
	catalog.Identities = &admission.ProjectIdentities{Remap: remap.Enabled, UIDBase: cfg.UIDBase, GIDBase: cfg.GIDBase, Count: cfg.IDCount}
	files := storage.New(db, storage.Config{
		Root: cfg.StorageRoot, ImportRoot: cfg.ImportRoot, GitTimeout: cfg.GitTimeout,
		JobUID: cfg.Policy.UID, JobGID: cfg.Policy.GID, Remap: remap,
		UIDBase: cfg.UIDBase, GIDBase: cfg.GIDBase, IDCount: cfg.IDCount,
	})
	if err := catalog.ReconcileIncomplete(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	if err := catalog.DisconnectAllSupervisors(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	docker, err := broker.New()
	if err != nil {
		_ = lis.Close()
		return err
	}
	defer docker.Close()
	networkName, gateway, err := docker.EnsureControlNetwork(context.Background())
	if err != nil {
		_ = lis.Close()
		return err
	}
	cfg.Policy.ControlNetwork = networkName
	cfg.Policy.ControlEndpoint = net.JoinHostPort(gateway.String(), fmt.Sprintf("%d", cfg.ControlPort))
	authority, err := supervisor.Open(cfg.CADir, cfg.CertLifetime)
	if err != nil {
		_ = lis.Close()
		return err
	}
	tlsConfig, err := authority.EnsureServer(gateway)
	if err != nil {
		_ = lis.Close()
		return err
	}
	control, err := net.Listen("tcp", cfg.Policy.ControlEndpoint)
	if err != nil {
		_ = lis.Close()
		return fmt.Errorf("control listen: %w", err)
	}
	controlSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)))
	supervisorv1.RegisterSupervisorServer(controlSrv, supervisor.NewServer(supervisorRegistrar{svc: catalog}))
	loop := &journal.Loop{
		DB: db, Runtime: dockerRuntime{client: docker}, Sidecars: dockerSidecar{client: docker},
		Issuer: certIssuer{auth: authority}, Dial: dialLauncher(docker),
		Now: time.Now, NewID: catalog.NewID, Policy: cfg.Policy, Mounts: files,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reconcile(ctx, loop)
	srv := api.NewGRPCServer(api.BuildInfo{Version: buildinfo.Version, Commit: buildinfo.Commit}, catalog, loop, files)
	log.Printf("listening on %s and %s", socketPath, cfg.Policy.ControlEndpoint)
	errCh := make(chan error, 2)
	go func() {
		errCh <- srv.Serve(lis)
	}()
	go func() {
		errCh <- controlSrv.Serve(control)
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		cancel()
		controlSrv.Stop()
		srv.GracefulStop()
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-sig:
		cancel()
		// Stop, rather than GracefulStop, so the sidecar's open stream does
		// not keep the process alive after the signal.
		controlSrv.Stop()
		srv.GracefulStop()
		return nil
	}
}

func loadRemap(user string) (storage.Remap, error) {
	if user == "none" {
		return storage.Remap{}, nil
	}
	if user == "" {
		return storage.Remap{}, errors.New("remap user is required")
	}
	uidStart, uidCount, err := storage.ReadSubordinate("/etc/subuid", user)
	if err != nil {
		return storage.Remap{}, err
	}
	gidStart, gidCount, err := storage.ReadSubordinate("/etc/subgid", user)
	if err != nil {
		return storage.Remap{}, err
	}
	return storage.Remap{Enabled: true, User: user, SubuidStart: uidStart, SubuidCount: uidCount, SubgidStart: gidStart, SubgidCount: gidCount}, nil
}

func reconcile(ctx context.Context, loop *journal.Loop) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := loop.Pass(ctx); err != nil && ctx.Err() == nil {
				log.Printf("converge: %v", err)
			}
		}
	}
}

// prepareSocket creates the socket directory and removes a leftover socket.
// A non-socket file at the same path is left in place and reported.
func prepareSocket(socketPath string) error {
	dir := filepath.Dir(socketPath)
	_, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create socket directory: %w", err)
		}
		// MkdirAll applies the process umask. Chmod the directory this call
		// created. An existing parent, such as /tmp, is left unchanged.
		if dir != "." {
			if err := os.Chmod(dir, 0o750); err != nil {
				return fmt.Errorf("chmod socket directory: %w", err)
			}
		}
	case err != nil:
		return fmt.Errorf("stat socket directory: %w", err)
	}
	info, err := os.Lstat(socketPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", socketPath)
	}
	if err := os.Remove(socketPath); err != nil {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}
