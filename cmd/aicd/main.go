package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	supervisorv1 "github.com/vansh5632/aic/gen/go/supervisor/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/api"
	"github.com/vansh5632/aic/internal/backup"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/buildinfo"
	"github.com/vansh5632/aic/internal/gateway"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"github.com/vansh5632/aic/internal/supervisor"
	"github.com/vansh5632/aic/internal/systemd"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		if err := runRestore(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "aicd restore: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "verify-backup" {
		if err := runVerifyBackup(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "aicd verify-backup: %v\n", err)
			os.Exit(1)
		}
		return
	}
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
	certRenewBefore := flag.Duration("sidecar-cert-renew-before", 0, "How early a generation certificate is renewed")
	controlPort := flag.Int("control-port", 0, "Port of the broker control listener")
	caDir := flag.String("ca-dir", "", "Directory of the host certificate authority")

	storageRoot := flag.String("storage-root", "", "Host directory that holds project storage")
	importRoot := flag.String("import-root", "", "Host directory directory imports may copy from")
	exportRoot := flag.String("export-root", "", "Host directory that holds whole-platform exports")
	gitTimeout := flag.Duration("git-clone-timeout", 0, "Time limit for one anonymous git clone")
	remapUser := flag.String("remap-user", "", "Subordinate user, or none")
	uidBase := flag.Uint("project-uid-base", 0, "First container user id allocated to a project")
	gidBase := flag.Uint("project-gid-base", 0, "First container group id allocated to a project")
	idCount := flag.Uint("project-id-count", 0, "How many container user and group ids may be allocated")

	workloadCPU := flag.Uint64("workload-cpu-millis", 0, "Workload CPU pool in milli-CPU")
	workloadMemory := flag.Uint64("workload-memory-bytes", 0, "Workload memory pool in bytes")
	workloadPids := flag.Uint64("workload-pids", 0, "Workload process pool")
	workloadSwap := flag.Uint64("workload-swap-bytes", 0, "Workload swap pool in bytes")

	controlCPU := flag.Uint64("control-cpu-millis", 0, "Control CPU pool in milli-CPU")
	controlMemory := flag.Uint64("control-memory-bytes", 0, "Control memory pool in bytes")
	controlPids := flag.Uint64("control-pids", 0, "Control process pool")
	controlSwap := flag.Uint64("control-swap-bytes", 0, "Control swap pool in bytes")

	headroomMemory := flag.Uint64("headroom-memory-bytes", 0, "Memory left outside platform.slice")
	memoryLow := flag.Uint64("control-memory-low-bytes", 0, "memory.low on the control slice")
	cpuWeight := flag.Uint64("cpu-weight", 0, "cpu.weight on the control and workload slices")
	overNum := flag.Uint64("cpu-overcommit-numerator", 0, "CPU admission overcommit numerator")
	overDen := flag.Uint64("cpu-overcommit-denominator", 0, "CPU admission overcommit denominator")

	storageBytes := flag.Uint64("storage-byte-pool", 0, "Storage byte pool")
	storageInodes := flag.Uint64("storage-inode-pool", 0, "Storage inode pool")

	psiCPUHigh := flag.Uint64("psi-cpu-high", 0, "PSI cpu some-avg10 high threshold, millionths of a full sample")
	psiCPULow := flag.Uint64("psi-cpu-low", 0, "PSI cpu some-avg10 low threshold, millionths of a full sample")
	psiMemoryHigh := flag.Uint64("psi-memory-high", 0, "PSI memory some-avg10 high threshold, millionths of a full sample")
	psiMemoryLow := flag.Uint64("psi-memory-low", 0, "PSI memory some-avg10 low threshold, millionths of a full sample")
	psiIOHigh := flag.Uint64("psi-io-high", 0, "PSI io some-avg10 high threshold, millionths of a full sample")
	psiIOLow := flag.Uint64("psi-io-low", 0, "PSI io some-avg10 low threshold, millionths of a full sample")
	psiSample := flag.Duration("psi-sample", 0, "How often PSI is read")
	psiSustain := flag.Duration("psi-sustain", 0, "How long a high PSI threshold must hold")
	psiRecovery := flag.Duration("psi-recovery", 0, "How long PSI must stay under the low threshold")

	networkPool := flag.String("network-pool", "", "IPv4 address pool")
	networkPrefix := flag.Int("network-prefix", 0, "Prefix length inside the address pool")

	probeInterval := flag.Duration("probe-interval", 0, "How often a probe may run")
	probeTimeout := flag.Duration("probe-timeout", 0, "How long one probe may wait")
	probeSuccess := flag.Int("probe-success-threshold", 0, "Consecutive probe successes before READY")
	probeFailure := flag.Int("probe-failure-threshold", 0, "Consecutive probe failures before UNHEALTHY")
	probeFreshness := flag.Duration("probe-freshness", 0, "How long a probe observation stays current")
	probeConcurrency := flag.Int("probe-concurrency", 0, "How many probes may run at once")
	probeBody := flag.Int("probe-body-limit", 0, "Readiness body bytes kept")
	probeIdentity := flag.String("probe-identity", "", "Probe identity, cgroupv2")
	probeCgroup := flag.String("probe-cgroup", "", "Absolute cgroup path the probe process must be in")
	probeLevel := flag.Int("probe-cgroup-level", 0, "cgroupv2 match level for the probe accept")

	reconcilePeriod := flag.Duration("reconcile-period", 0, "How often a full network inspection runs")
	resolver := flag.String("approved-resolver", "", "Approved DNS resolver address")

	fwHelper := flag.String("firewall-helper", "", "Path of the aic-fw helper")
	fwDir := flag.String("firewall-dir", "", "Directory for the root-owned policy file")
	bridgePrefix := flag.String("fw-bridge-prefix", "", "Host bridge name prefix")
	inetTable := flag.String("fw-inet-table", "", "Inet nft table name")
	inetChain := flag.String("fw-inet-chain", "", "Inet nft chain name")
	inetPriority := flag.String("fw-inet-priority", "", "Inet hook priority expression")
	bridgeTable := flag.String("fw-bridge-table", "", "Bridge nft table name")
	bridgeChain := flag.String("fw-bridge-chain", "", "Bridge nft chain name")
	bridgePriority := flag.String("fw-bridge-priority", "", "Bridge hook priority expression")
	bootInet := flag.String("fw-boot-inet-table", "", "Boot inet nft table name")
	bootBridge := flag.String("fw-boot-bridge-table", "", "Boot bridge nft table name")
	bootPriority := flag.String("fw-boot-priority", "", "Boot hook priority expression")
	quarantineInet := flag.String("fw-quarantine-inet-table", "", "Quarantine inet nft table name")
	quarantineBridge := flag.String("fw-quarantine-bridge-table", "", "Quarantine bridge nft table name")
	quarantinePriority := flag.String("fw-quarantine-priority", "", "Quarantine hook priority expression")

	driftInterval := flag.Duration("drift-interval", 0, "How often firewall and bridge drift is inspected")
	driftTimeout := flag.Duration("drift-timeout", 0, "How long one drift inspection may wait")
	driftStale := flag.Duration("drift-stale-limit", 0, "How long a missing inspection may last before traffic is blocked")
	removeTimeout := flag.Duration("network-remove-timeout", 0, "Bound on one network removal")

	exposurePortMin := flag.Int("exposure-port-min", 0, "First host port in the exposure pool")
	exposurePortMax := flag.Int("exposure-port-max", 0, "Last host port in the exposure pool")
	exposureDrain := flag.Duration("exposure-drain-deadline", 0, "Planned exposure drain deadline")
	gatewaySocket := flag.String("gateway-socket", "", "Unix socket the gateway dials")
	gatewayUID := flag.Uint("gateway-uid", 0, "User id of the unprivileged gateway")
	gatewayGID := flag.Uint("gateway-gid", 0, "Group id of the unprivileged gateway")
	exposureConnect := flag.Duration("exposure-connect-timeout", 0, "Gateway upstream dial timeout")
	exposureIdle := flag.Duration("exposure-idle-timeout", 0, "Gateway idle timeout")
	exposureLease := flag.Duration("exposure-grant-lease", 0, "Gateway route lease")
	exposureBuffer := flag.Int("exposure-buffer-bytes", 0, "Gateway copy buffer size")
	approvedPorts := flag.String("exposure-approved-ports", "", "Comma-separated approved host ports")
	gatewayUnit := flag.String("gateway-unit", "", "systemd unit used to fence the gateway")
	bridgeOutput := flag.Bool("exposure-bridge-output-identity", false, "Install optional bridge output identity rules")
	terminalGrace := flag.Duration("terminal-hangup-grace", 0, "Grace before a disconnected terminal is killed")
	terminalMax := flag.Int("terminal-max-per-environment", 0, "Maximum concurrent terminals on one environment")
	terminalMaxMsg := flag.Int("terminal-max-message-bytes", 0, "Maximum terminal message size")
	flag.Parse()
	if err := requireFlags(
		"launcher", "job-cancel-grace", "runtime-stop-grace", "termination-verify", "job-uid", "job-gid",
		"sidecar", "sidecar-image", "sidecar-cpu-millis", "sidecar-memory-bytes", "sidecar-pids",
		"sidecar-redial", "sidecar-cert-lifetime", "sidecar-cert-renew-before", "control-port", "ca-dir",
		"storage-root", "import-root", "git-clone-timeout", "remap-user",
		"project-uid-base", "project-gid-base", "project-id-count",
		"workload-cpu-millis", "workload-memory-bytes", "workload-pids", "workload-swap-bytes",
		"control-cpu-millis", "control-memory-bytes", "control-pids", "control-swap-bytes",
		"headroom-memory-bytes", "control-memory-low-bytes", "cpu-weight",
		"cpu-overcommit-numerator", "cpu-overcommit-denominator",
		"storage-byte-pool", "storage-inode-pool",
		"psi-cpu-high", "psi-cpu-low", "psi-memory-high", "psi-memory-low", "psi-io-high", "psi-io-low",
		"psi-sample", "psi-sustain", "psi-recovery",
		"network-pool", "network-prefix", "fw-bridge-prefix",
		"probe-interval", "probe-timeout", "probe-success-threshold", "probe-failure-threshold",
		"probe-freshness", "probe-concurrency", "probe-body-limit",
		"probe-identity", "probe-cgroup", "reconcile-period", "approved-resolver",
		"firewall-helper", "firewall-dir",
		"fw-inet-table", "fw-inet-chain", "fw-inet-priority",
		"fw-bridge-table", "fw-bridge-chain", "fw-bridge-priority",
		"fw-boot-inet-table", "fw-boot-bridge-table", "fw-boot-priority",
		"fw-quarantine-inet-table", "fw-quarantine-bridge-table", "fw-quarantine-priority",
		"drift-interval", "drift-timeout", "drift-stale-limit",
		"network-remove-timeout",
		"exposure-port-min", "exposure-port-max", "exposure-drain-deadline",
		"gateway-socket", "gateway-uid", "gateway-gid",
		"exposure-connect-timeout", "exposure-idle-timeout", "exposure-grant-lease",
		"exposure-buffer-bytes",
		"terminal-hangup-grace", "terminal-max-per-environment",
		"terminal-max-message-bytes",
	); err != nil {
		log.Fatal(err)
	}
	policy, err := policyInput(policyNumbers{
		workloadCPU: *workloadCPU, workloadMemory: *workloadMemory, workloadPids: *workloadPids, workloadSwap: *workloadSwap,
		controlCPU: *controlCPU, controlMemory: *controlMemory, controlPids: *controlPids, controlSwap: *controlSwap,
		headroom: *headroomMemory, memoryLow: *memoryLow, cpuWeight: *cpuWeight, overNum: *overNum, overDen: *overDen,
		storageBytes: *storageBytes, storageInodes: *storageInodes,
		psiCPUHigh: *psiCPUHigh, psiCPULow: *psiCPULow, psiMemoryHigh: *psiMemoryHigh, psiMemoryLow: *psiMemoryLow,
		psiIOHigh: *psiIOHigh, psiIOLow: *psiIOLow, psiSample: *psiSample, psiSustain: *psiSustain, psiRecovery: *psiRecovery,
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := run(daemonConfig{
		Socket: *socketPath, DB: *dbPath, Migrations: *migrationsDir, CADir: *caDir,
		CertLifetime: *certLifetime, CertRenewBefore: *certRenewBefore, ControlPort: *controlPort,
		StorageRoot: *storageRoot, ImportRoot: *importRoot, ExportRoot: *exportRoot, GitTimeout: *gitTimeout,
		RemapUser: *remapUser, UIDBase: uint32(*uidBase), GIDBase: uint32(*gidBase), IDCount: uint32(*idCount),
		Pools: systemd.Pools{
			HeadroomMemory: *headroomMemory,
			Control: systemd.Limits{
				CPUMillis: *controlCPU, MemoryBytes: *controlMemory, SwapBytes: *controlSwap,
				Pids: *controlPids, MemoryLow: *memoryLow, CPUWeight: *cpuWeight,
			},
			Workload: systemd.Limits{
				CPUMillis: *workloadCPU, MemoryBytes: *workloadMemory, SwapBytes: *workloadSwap,
				Pids: *workloadPids, CPUWeight: *cpuWeight,
			},
			OvercommitNum: *overNum, OvercommitDen: *overDen,
		},
		Host: policy,
		Network: network.DaemonConfig{
			Pool: *networkPool, Prefix: *networkPrefix, BridgePrefix: *bridgePrefix,
			Probe: network.ProbeConfig{
				Interval: *probeInterval, Timeout: *probeTimeout,
				SuccessThreshold: *probeSuccess, FailureThreshold: *probeFailure,
				Freshness: *probeFreshness, Concurrency: *probeConcurrency,
				BodyLimit: *probeBody, Identity: *probeIdentity, Cgroup: *probeCgroup, Level: *probeLevel,
			},
			Reconcile: *reconcilePeriod, Resolver: *resolver, RemoveTimeout: *removeTimeout,
			Helper: *fwHelper, Dir: *fwDir,
			Hooks: network.Hooks{
				InetTable: *inetTable, InetChain: *inetChain, InetPriority: *inetPriority,
				BridgeTable: *bridgeTable, BridgeChain: *bridgeChain, BridgePriority: *bridgePriority,
			},
			BootInetTable: *bootInet, BootBridgeTable: *bootBridge, BootPriority: *bootPriority,
			QuarantineInet: *quarantineInet, QuarantineBridge: *quarantineBridge, QuarantinePriority: *quarantinePriority,
			Drift: network.DriftConfig{Interval: *driftInterval, Timeout: *driftTimeout, Stale: *driftStale},
		},
		Exposure: gateway.Config{
			PortMin: *exposurePortMin, PortMax: *exposurePortMax, DrainDeadline: *exposureDrain,
			SocketPath: *gatewaySocket, UID: uint32(*gatewayUID), GID: uint32(*gatewayGID),
			GatewayUnit: *gatewayUnit, ConnectTimeout: *exposureConnect, IdleTimeout: *exposureIdle,
			GrantLease: *exposureLease, BufferBytes: *exposureBuffer, ApprovedPorts: parsePorts(*approvedPorts),
		},
		BridgeOutputIdentity: *bridgeOutput,
		Terminal: api.TerminalConfig{
			HangupGraceMs: uint64(terminalGrace.Milliseconds()), MaxPerEnvironment: *terminalMax,
			MaxMessageBytes: *terminalMaxMsg,
			JobUID:          uint32(*jobUID), JobGID: uint32(*jobGID),
		},
		Policy: journal.Policy{
			JobCancel: *jobCancel, RuntimeStop: *runtimeStop, Verify: *verify,
			UID: uint32(*jobUID), GID: uint32(*jobGID), LauncherPath: *launcherPath,
			SidecarPath: *sidecarPath, SidecarImage: *sidecarImage,
			SidecarCPU: *sidecarCPU, SidecarMemory: *sidecarMemory, SidecarPids: *sidecarPids,
			SidecarRedial: *sidecarRedial, SidecarCertRenewBefore: *certRenewBefore,
		},
	}); err != nil {
		log.Fatal(err)
	}
}

type daemonConfig struct {
	Socket               string
	DB                   string
	Migrations           string
	CADir                string
	CertLifetime         time.Duration
	CertRenewBefore      time.Duration
	ControlPort          int
	Policy               journal.Policy
	StorageRoot          string
	ImportRoot           string
	ExportRoot           string
	GitTimeout           time.Duration
	RemapUser            string
	UIDBase              uint32
	GIDBase              uint32
	IDCount              uint32
	Pools                systemd.Pools
	Host                 admission.PolicyInput
	Network              network.DaemonConfig
	Exposure             gateway.Config
	BridgeOutputIdentity bool
	Terminal             api.TerminalConfig
}

func validateCertRenewBefore(set bool, renewBefore, lifetime time.Duration) error {
	if !set {
		return errors.New("sidecar-cert-renew-before is required")
	}
	if renewBefore <= 0 {
		return errors.New("sidecar-cert-renew-before must be a positive duration")
	}
	if lifetime <= 0 || renewBefore >= lifetime {
		return errors.New("sidecar-cert-renew-before must be shorter than the certificate lifetime")
	}
	return nil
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
	if err := validateCertRenewBefore(true, cfg.CertRenewBefore, cfg.CertLifetime); err != nil {
		return err
	}
	if cfg.GitTimeout <= 0 || cfg.UIDBase < 1 || cfg.GIDBase < 1 || cfg.IDCount < 1 {
		return errors.New("git clone timeout, project uid base, project gid base, and project id count are required")
	}
	if cfg.Terminal.MaxPerEnvironment <= 0 || cfg.Terminal.MaxMessageBytes <= 0 {
		return errors.New("terminal limit and message size are required")
	}
	remap, err := loadRemap(cfg.RemapUser)
	if err != nil {
		return err
	}
	if err := storage.PrepareRoots(cfg.StorageRoot, cfg.ImportRoot); err != nil {
		return err
	}
	if cfg.ExportRoot != "" {
		if err := backup.CheckExportRoot(cfg.ExportRoot, cfg.StorageRoot, cfg.ImportRoot); err != nil {
			return err
		}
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
	exports := &backup.Service{DB: db, Config: backup.Config{
		ExportRoot: cfg.ExportRoot, StorageRoot: cfg.StorageRoot, ImportRoot: cfg.ImportRoot,
		Version: buildinfo.Version, Commit: buildinfo.Commit,
		UIDBase: cfg.UIDBase, GIDBase: cfg.GIDBase, IDCount: cfg.IDCount,
		JobUID: cfg.Policy.UID, JobGID: cfg.Policy.GID, RemapUser: cfg.RemapUser,
		Remap: storage.OwnerMap{
			Enabled: remap.Enabled, SubuidStart: remap.SubuidStart, SubuidCount: remap.SubuidCount,
			SubgidStart: remap.SubgidStart, SubgidCount: remap.SubgidCount,
		},
	}}
	if err := exports.Recover(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	catalog := admission.New(db)
	if err := catalog.EnsurePolicy(context.Background(), cfg.Host); err != nil {
		_ = lis.Close()
		return err
	}
	catalog.Durations = admission.Durations{JobCancel: cfg.Policy.JobCancel, RuntimeStop: cfg.Policy.RuntimeStop, Verify: cfg.Policy.Verify}
	catalog.DrainDeadline = cfg.Exposure.DrainDeadline
	catalog.Identities = &admission.ProjectIdentities{Remap: remap.Enabled, UIDBase: cfg.UIDBase, GIDBase: cfg.GIDBase, Count: cfg.IDCount}
	files := storage.New(db, storage.Config{
		Root: cfg.StorageRoot, ImportRoot: cfg.ImportRoot, GitTimeout: cfg.GitTimeout,
		JobUID: cfg.Policy.UID, JobGID: cfg.Policy.GID, Remap: remap,
		UIDBase: cfg.UIDBase, GIDBase: cfg.GIDBase, IDCount: cfg.IDCount,
	})
	files.Quotas = storage.XFSQuota{}
	files.Admission = catalog
	pendingRestore, err := db.Queries().GetRestoreState(context.Background())
	if err != nil {
		_ = lis.Close()
		return err
	}
	if pendingRestore.Pending == 0 {
		if err := catalog.ReconcileIncomplete(context.Background()); err != nil {
			_ = lis.Close()
			return err
		}
	}
	if err := catalog.DisconnectAllSupervisors(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	if err := cfg.Pools.Validate(); err != nil {
		_ = lis.Close()
		return err
	}
	if err := cfg.Exposure.Validate(); err != nil {
		_ = lis.Close()
		return err
	}
	pool, err := cfg.Network.Validate()
	if err != nil {
		_ = lis.Close()
		return err
	}
	hostMemory, err := systemd.HostMemoryBytes("/proc/meminfo")
	if err != nil {
		_ = lis.Close()
		return err
	}
	if err := cfg.Pools.Fits(hostMemory, uint64(runtime.NumCPU())*1000); err != nil {
		_ = lis.Close()
		return err
	}
	docker, err := broker.New()
	if err != nil {
		_ = lis.Close()
		return err
	}
	exports.Docker = backupDocker{client: docker}
	defer docker.Close()
	driverName, driverVersion, err := docker.CgroupDriver(context.Background())
	if err != nil {
		_ = lis.Close()
		return err
	}
	if err := systemd.Check("/sys/fs/cgroup", systemd.Driver{Name: driverName, Version: driverVersion}); err != nil {
		_ = lis.Close()
		return err
	}
	slices, err := systemd.Dial(context.Background())
	if err != nil {
		_ = lis.Close()
		return err
	}
	defer slices.Close()
	if err := slices.EnsureParents(context.Background(), cfg.Pools); err != nil {
		_ = lis.Close()
		return err
	}
	for _, rel := range []string{
		systemd.PlatformSlice,
		systemd.PlatformSlice + "/" + systemd.ControlSlice,
		systemd.PlatformSlice + "/" + systemd.WorkloadSlice,
	} {
		dir := "/sys/fs/cgroup/" + rel
		if err := systemd.EnableDelegation(dir); err != nil {
			_ = lis.Close()
			return err
		}
		if err := systemd.RequireDelegation(dir); err != nil {
			_ = lis.Close()
			return err
		}
	}
	networkName, controlGateway, err := docker.EnsureControlNetwork(context.Background())
	if err != nil {
		_ = lis.Close()
		return err
	}
	cfg.Policy.ControlNetwork = networkName
	cfg.Policy.ControlEndpoint = net.JoinHostPort(controlGateway.String(), fmt.Sprintf("%d", cfg.ControlPort))
	authority, err := supervisor.Open(cfg.CADir, cfg.CertLifetime)
	if err != nil {
		_ = lis.Close()
		return err
	}
	if pendingRestore.Pending != 0 {
		start := &backup.FirstStart{
			DB: db, Docker: backupDocker{client: docker}, StorageRoot: cfg.StorageRoot,
			Quotas: storage.XFSQuota{}, Now: time.Now, NewID: catalog.NewID,
			EnsurePolicy: func(ctx context.Context) error {
				return catalog.EnsurePolicy(ctx, cfg.Host)
			},
		}
		if err := start.Run(context.Background()); err != nil {
			_ = lis.Close()
			return err
		}
	}
	tlsConfig, err := authority.EnsureServer(controlGateway)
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
	controlView, err := docker.InspectNetwork(context.Background(), networkName)
	if err != nil {
		_ = lis.Close()
		return err
	}
	controlNet, err := network.ParseCIDR(controlView.Subnet)
	if err != nil {
		_ = lis.Close()
		return err
	}
	bridges := bridgeAdapter{client: docker, timeout: cfg.Network.RemoveTimeout}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return fmt.Errorf("read host boot identity: %w", err)
	}
	loop := &journal.Loop{
		BootID:        strings.TrimSpace(string(bootID)),
		DB:            db,
		Runtime:       dockerRuntime{client: docker},
		Sidecars:      dockerSidecar{client: docker},
		Issuer:        certIssuer{auth: authority},
		Dial:          dialLauncher(docker),
		Now:           time.Now,
		NewID:         catalog.NewID,
		Policy:        cfg.Policy,
		Mounts:        files,
		Slices:        projectSlices{client: slices, workload: cfg.Pools.Workload},
		Capacity:      catalog,
		Cgroups:       cgroupBridge{client: docker},
		Scheduler:     catalog,
		NetworkAdmit:  catalog.NetworkReady,
		NetworkPolicy: catalog.NetworkPolicyReady,
		NetworkOf:     catalog.NetworkName,
		AliasOf:       catalog.AliasName,
		Resolver:      cfg.Network.Resolver,
		Endpoints:     bridges,
	}
	nets := &networkService{
		DB:           db,
		Bridges:      bridges,
		Pool:         pool,
		Prefix:       cfg.Network.Prefix,
		BridgePrefix: cfg.Network.BridgePrefix,
		Extra:        []network.Interval{controlNet},
		DockerIPAM: func(ctx context.Context) ([]network.Interval, error) {
			rows, err := docker.ListNetworkIPAM(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]network.Interval, 0, len(rows))
			for _, row := range rows {
				iv, err := network.ParseCIDR(row.Subnet)
				if err != nil {
					return nil, err
				}
				out = append(out, iv)
			}
			return out, nil
		},
		ControlNet: func(ctx context.Context) ([]network.Interval, error) {
			view, err := docker.InspectNetwork(ctx, networkName)
			if err != nil {
				return nil, err
			}
			if !view.Present || view.Subnet == "" {
				return nil, fmt.Errorf("control network subnet is unknown")
			}
			iv, err := network.ParseCIDR(view.Subnet)
			if err != nil {
				return nil, err
			}
			return []network.Interval{iv}, nil
		},
		HostAddrs:          hostIPv4Networks,
		Hooks:              cfg.Network.Hooks,
		Resolver:           cfg.Network.Resolver,
		Timeout:            cfg.Network.RemoveTimeout,
		BootInet:           cfg.Network.BootInetTable,
		BootBridge:         cfg.Network.BootBridgeTable,
		QuarantineInet:     cfg.Network.QuarantineInet,
		QuarantineBridge:   cfg.Network.QuarantineBridge,
		QuarantinePriority: cfg.Network.QuarantinePriority,
		Apply:              applyFirewall(cfg.Network.Helper, cfg.Network.Dir, cfg.Network.Hooks.InetTable, cfg.Network.Hooks.BridgeTable),
		RetireBoot:         retireBoot(cfg.Network.Helper, cfg.Network.BootInetTable, cfg.Network.BootBridgeTable),
		Quarantine:         quarantineFirewall(cfg.Network),
		GuardLoaded:        guardLoaded(cfg.Network.Helper, cfg.Network.BootInetTable, cfg.Network.BootBridgeTable),
		Inspect:            inspectFirewall(cfg.Network.Helper),
		BootID:             strings.TrimSpace(string(bootID)),
		Drift:              cfg.Network.Drift,
		EndpointCurrent: func(ctx context.Context, networkID, containerID string, saved journal.Endpoint) (bool, error) {
			return docker.EndpointCurrent(ctx, networkID, containerID, broker.EndpointView{
				IP:      saved.IP,
				MAC:     saved.MAC,
				Veth:    saved.Veth,
				IfIndex: saved.IfIndex,
			})
		},
		Now:                  time.Now,
		NewID:                catalog.NewID,
		GatewayUID:           cfg.Exposure.UID,
		BridgeOutputIdentity: cfg.BridgeOutputIdentity,
		ProbePath:            cfg.Network.Probe.Cgroup,
		ProbeLevel:           cfg.Network.Probe.Level,
		DrainDeadline:        cfg.Exposure.DrainDeadline,
		Recreate: func(ctx context.Context, key, projectID, name, image string, cpu, memory, pids int64) error {
			_, err := catalog.Recreate(ctx, key, projectID, name, image, cpu, memory, pids)
			return err
		},
	}
	gwServer := &gateway.Server{
		DB:     db,
		Config: cfg.Exposure,
		Now:    time.Now,
		NewID:  catalog.NewID,
	}
	exposures := &gateway.Service{
		DB:      db,
		Config:  cfg.Exposure,
		Policy:  nets,
		Gateway: gwServer,
		Inspect: gateway.KernelInspector{},
		Now:     time.Now,
		NewID:   catalog.NewID,
	}
	gwServer.OnConnect = func() {
		_ = exposures.Reconcile(context.Background())
	}
	nets.Exposures = exposures
	loop.Exposures = exposures
	loop.Attachments = nets
	nets.guardCreates()
	if err := nets.RestoreNetworks(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	if err := nets.StartFirewall(context.Background()); errors.Is(err, journal.ErrCrashed) {
		_ = lis.Close()
		return err
	} else if err != nil {
		// The boot guard is still loaded. The network watch tries again.
		log.Printf("firewall is not ready, managed networks stay blocked: %v", err)
	}
	if err := nets.ResumeRecovers(context.Background()); errors.Is(err, journal.ErrCrashed) {
		_ = lis.Close()
		return err
	} else if err != nil {
		log.Printf("network recover was not resumed: %v", err)
	}
	catalog.FirewallReady = nets.FirewallReady
	if err := bumpInstallation(db); err != nil {
		_ = lis.Close()
		return err
	}
	if err := prepareSocket(cfg.Exposure.SocketPath); err != nil {
		_ = lis.Close()
		return err
	}
	gwLis, err := net.Listen("unix", cfg.Exposure.SocketPath)
	if err != nil {
		_ = lis.Close()
		return fmt.Errorf("gateway listen: %w", err)
	}
	if err := os.Chmod(cfg.Exposure.SocketPath, 0o660); err != nil {
		_ = gwLis.Close()
		_ = lis.Close()
		return err
	}
	if err := os.Chown(cfg.Exposure.SocketPath, 0, int(cfg.Exposure.GID)); err != nil {
		_ = gwLis.Close()
		_ = lis.Close()
		return err
	}
	if err := allowGatewayDir(cfg.Exposure.SocketPath, cfg.Exposure.GID); err != nil {
		_ = gwLis.Close()
		_ = lis.Close()
		return err
	}
	gwGRPC := gateway.GRPCServer(cfg.Exposure.UID, gwServer)
	if err := loop.ReconcileAllocations(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reconcile(ctx, loop)
	go watchPressure(ctx, catalog, cfg.Host)
	go watchNetworks(ctx, nets, docker, cfg.Network)
	go watchProbes(ctx, nets, cfg.Network)
	go watchDrift(ctx, nets, func(ctx context.Context, note func()) { _ = docker.WatchHints(ctx, note) }, cfg.Network)
	terminals := &api.TerminalAPI{
		Admission: catalog, Files: files, Docker: dockerTerminal{client: docker}, Config: cfg.Terminal,
	}
	srv := api.NewGRPCServer(api.BuildInfo{Version: buildinfo.Version, Commit: buildinfo.Commit}, catalog, loop, files, nets, terminals)
	apiv1.RegisterExposureServiceServer(srv, &api.ExposureAPI{Exposures: exposures})
	apiv1.RegisterBackupServiceServer(srv, &api.BackupAPI{Exports: exports})
	apiv1.RegisterTerminalServiceServer(srv, terminals)
	log.Printf("listening on %s and %s", socketPath, cfg.Policy.ControlEndpoint)
	errCh := make(chan error, 3)
	go func() {
		errCh <- srv.Serve(lis)
	}()
	go func() {
		errCh <- controlSrv.Serve(control)
	}()
	go func() {
		errCh <- gwGRPC.Serve(gwLis)
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		cancel()
		controlSrv.Stop()
		gwGRPC.Stop()
		srv.Stop()
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-sig:
		cancel()
		// Stop, rather than GracefulStop, so the sidecar's open stream or a
		// terminal client that is not reading does not keep the process alive.
		controlSrv.Stop()
		gwGRPC.Stop()
		srv.Stop()
		return nil
	}
}

type policyNumbers struct {
	workloadCPU, workloadMemory, workloadPids, workloadSwap uint64
	controlCPU, controlMemory, controlPids, controlSwap     uint64
	headroom, memoryLow, cpuWeight, overNum, overDen        uint64
	storageBytes, storageInodes                             uint64
	psiCPUHigh, psiCPULow, psiMemoryHigh, psiMemoryLow      uint64
	psiIOHigh, psiIOLow                                     uint64
	psiSample, psiSustain, psiRecovery                      time.Duration
}

func policyInput(n policyNumbers) (admission.PolicyInput, error) {
	values := []struct {
		name string
		raw  uint64
	}{
		{"workload cpu", n.workloadCPU}, {"workload memory", n.workloadMemory}, {"workload pids", n.workloadPids},
		{"workload swap", n.workloadSwap}, {"control cpu", n.controlCPU}, {"control memory", n.controlMemory},
		{"control pids", n.controlPids}, {"control swap", n.controlSwap}, {"headroom", n.headroom},
		{"memory.low", n.memoryLow}, {"cpu.weight", n.cpuWeight}, {"overcommit numerator", n.overNum},
		{"overcommit denominator", n.overDen}, {"storage bytes", n.storageBytes}, {"storage inodes", n.storageInodes},
		{"psi cpu high", n.psiCPUHigh}, {"psi cpu low", n.psiCPULow}, {"psi memory high", n.psiMemoryHigh},
		{"psi memory low", n.psiMemoryLow}, {"psi io high", n.psiIOHigh}, {"psi io low", n.psiIOLow},
	}
	out := make([]int64, len(values))
	for i, value := range values {
		if value.raw > uint64(math.MaxInt64) {
			return admission.PolicyInput{}, fmt.Errorf("%s does not fit in an integer", value.name)
		}
		out[i] = int64(value.raw)
	}
	return admission.PolicyInput{
		WorkloadCPU: out[0], WorkloadMemory: out[1], WorkloadPids: out[2], WorkloadSwap: out[3],
		ControlCPU: out[4], ControlMemory: out[5], ControlPids: out[6], ControlSwap: out[7],
		HeadroomMemory: out[8], ControlMemoryLow: out[9], CPUWeight: out[10], OvercommitNum: out[11], OvercommitDen: out[12],
		StorageBytes: out[13], StorageInodes: out[14],
		PSICpuHigh: out[15], PSICpuLow: out[16], PSIMemoryHigh: out[17], PSIMemoryLow: out[18], PSIIOHigh: out[19], PSIIOLow: out[20],
		PSISample: n.psiSample, PSISustain: n.psiSustain, PSIRecovery: n.psiRecovery,
	}, nil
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

func allowGatewayDir(socketPath string, gid uint32) error {
	dir := filepath.Dir(socketPath)
	switch dir {
	case "/", "/tmp", "/run", "/var/run", ".":
		return nil
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		return fmt.Errorf("chmod gateway socket directory: %w", err)
	}
	if err := os.Chown(dir, 0, int(gid)); err != nil {
		return fmt.Errorf("chown gateway socket directory: %w", err)
	}
	return nil
}

func parsePorts(text string) []int {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var ports []int
	for _, part := range strings.Split(text, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			continue
		}
		ports = append(ports, n)
	}
	return ports
}

func bumpInstallation(db *store.DB) error {
	state, err := db.Queries().GetInstallationState(context.Background())
	if err != nil {
		return err
	}
	next := state.InstallationEpoch + 1
	_, err = db.Queries().UpdateInstallationEpoch(context.Background(), sqlcgen.UpdateInstallationEpochParams{
		InstallationEpoch: next, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano), InstallationEpoch_2: next,
	})
	return err
}
