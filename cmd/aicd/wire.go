package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	launcherv1 "github.com/vansh5632/aic/gen/go/launcher/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/api"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/launcherclient"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/supervisor"
)

type dockerRuntime struct{ client *broker.Client }

var firewallMu sync.Mutex

// applyFirewall is the only caller of aic-fw apply. It writes the policy,
// requires root ownership, and returns the helper's observed nft JSON.
// The helper feeds the read bytes to nft on stdin; it does not re-read the file.
func applyFirewall(helper, dir, inetTable, bridgeTable string) func(string) ([]byte, error) {
	return func(body string) ([]byte, error) {
		firewallMu.Lock()
		defer firewallMu.Unlock()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, "policy.nft")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return nil, err
		}
		if err := os.Chown(path, 0, 0); err != nil {
			return nil, err
		}
		cmd := exec.Command(helper, "apply", "--policy", path, "--inet-table", inetTable, "--bridge-table", bridgeTable)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("%w: %s", err, stderr.String())
		}
		return stdout.Bytes(), nil
	}
}

func retireBoot(helper, inetTable, bridgeTable string) func() error {
	return func() error {
		firewallMu.Lock()
		defer firewallMu.Unlock()
		cmd := exec.Command(helper, "retire-boot", "--inet-table", inetTable, "--bridge-table", bridgeTable)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
}

func quarantineFirewall(cfg network.DaemonConfig) func(network.QuarantineScope) ([]byte, error) {
	return func(scope network.QuarantineScope) ([]byte, error) {
		args := []string{"quarantine", "--inet-table", cfg.QuarantineInet, "--bridge-table", cfg.QuarantineBridge,
			"--priority", cfg.QuarantinePriority, "--prefix", cfg.BridgePrefix}
		if scope.Empty() {
			args = append(args, "--clear")
		}
		if scope.All {
			args = append(args, "--all")
		}
		for _, target := range scope.Targets {
			args = append(args, "--target", target.Bridge+"="+target.Subnet)
		}
		return runFirewall(cfg.Helper, args...)
	}
}

func inspectFirewall(helper string) func(string, string) ([]byte, error) {
	return func(inetTable, bridgeTable string) ([]byte, error) {
		return runFirewall(helper, "inspect", "--inet-table", inetTable, "--bridge-table", bridgeTable)
	}
}

func guardLoaded(helper, inetTable, bridgeTable string) func() (bool, error) {
	return func() (bool, error) {
		out, err := runFirewall(helper, "boot-state", "--inet-table", inetTable, "--bridge-table", bridgeTable)
		return strings.TrimSpace(string(out)) == "present", err
	}
}

func runFirewall(helper string, args ...string) ([]byte, error) {
	firewallMu.Lock()
	defer firewallMu.Unlock()
	cmd := exec.Command(helper, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, stderr.String())
	}
	return stdout.Bytes(), nil
}

type bridgeAdapter struct {
	client  *broker.Client
	timeout time.Duration
}

func (a bridgeAdapter) CreateBridge(ctx context.Context, spec journal.BridgeSpec) (string, error) {
	return a.client.CreateNetwork(ctx, broker.NetworkSpec{
		Name: spec.Name, ProjectID: spec.ProjectID, ResourceID: spec.ResourceID, Generation: spec.Generation,
		OperationID: spec.OperationID, Subnet: spec.Subnet, Bridge: spec.Bridge, Internal: spec.Internal, Timeout: a.timeout,
	})
}

func (a bridgeAdapter) InspectBridge(ctx context.Context, spec journal.BridgeSpec) (journal.BridgeView, error) {
	view, err := a.client.InspectNetwork(ctx, spec.Name)
	if err != nil {
		return journal.BridgeView{}, err
	}
	return journal.BridgeView{
		ID: view.ID, Subnet: view.Subnet, ProjectID: view.ProjectID, ResourceID: view.ResourceID,
		Generation: view.Generation, Present: view.Present,
	}, nil
}

func (a bridgeAdapter) RemoveBridge(ctx context.Context, name string, timeout time.Duration) error {
	return a.client.RemoveNetwork(ctx, name, timeout)
}

func (a bridgeAdapter) InspectEndpoint(ctx context.Context, networkName, containerID string) (journal.Endpoint, error) {
	view, err := a.client.InspectEndpoint(ctx, networkName, containerID)
	return journal.Endpoint{IP: view.IP, MAC: view.MAC, Veth: view.Veth, IfIndex: view.IfIndex}, err
}

func (d dockerRuntime) ImageID(ctx context.Context, ref string) (string, error) {
	return d.client.ImageID(ctx, ref)
}

func (d dockerRuntime) Create(ctx context.Context, spec journal.RuntimeSpec) (string, error) {
	mounts := make([]broker.MountSpec, 0, len(spec.Mounts))
	for _, mount := range spec.Mounts {
		mounts = append(mounts, broker.MountSpec{Source: mount.Source, Target: mount.Target, ReadOnly: mount.ReadOnly})
	}
	return d.client.Create(ctx, broker.RuntimeSpec{
		Name: spec.Name, Image: spec.Image, LauncherPath: spec.LauncherPath,
		EnvironmentID: spec.EnvironmentID, ProjectID: spec.ProjectID,
		Generation: spec.Generation, RuntimeID: spec.RuntimeID,
		CPUMillis: spec.CPUMillis, MemoryBytes: spec.MemoryBytes, Pids: spec.Pids,
		CgroupParent: spec.CgroupParent, Mounts: mounts, Network: spec.Network, Resolver: spec.Resolver, Alias: spec.Alias,
	})
}

func (d dockerRuntime) Start(ctx context.Context, id string) error {
	return d.client.Start(ctx, id)
}

func (d dockerRuntime) Stop(ctx context.Context, id string, timeoutSeconds int) error {
	err := d.client.Stop(ctx, id, timeoutSeconds)
	if errors.Is(err, broker.ErrNotFound) {
		return journal.ErrNotFound
	}
	return err
}

func (d dockerRuntime) FindByLabels(ctx context.Context, labels map[string]string) ([]journal.Container, error) {
	found, err := d.client.FindByLabels(ctx, labels)
	if err != nil {
		return nil, err
	}
	out := make([]journal.Container, 0, len(found))
	for _, item := range found {
		out = append(out, journal.Container{ID: item.ID, Running: item.Running, Status: item.Status, Role: item.Labels[broker.LabelRole]})
	}
	return out, nil
}

func (d dockerRuntime) Remove(ctx context.Context, id string) error {
	return removeContainer(ctx, d.client, id)
}

func removeContainer(ctx context.Context, docker *broker.Client, id string) error {
	err := docker.Remove(ctx, id)
	if errors.Is(err, broker.ErrNotFound) {
		return journal.ErrNotFound
	}
	return err
}

func (d dockerRuntime) CopyAttemptLog(ctx context.Context, containerID, attemptID string, logMaxBytes int64) ([]byte, error) {
	data, err := d.client.CopyAttemptLog(ctx, containerID, attemptID, logMaxBytes)
	if errors.Is(err, broker.ErrNotFound) {
		return nil, journal.ErrNotFound
	}
	if errors.Is(err, broker.ErrLogArchiveRefused) {
		return nil, api.ErrLogArchiveRefused
	}
	return data, err
}

func (d dockerRuntime) Inspect(ctx context.Context, id string) (journal.Container, error) {
	state, err := d.client.Inspect(ctx, id)
	if err != nil {
		if errors.Is(err, broker.ErrNotFound) {
			return journal.Container{}, journal.ErrNotFound
		}
		return journal.Container{}, err
	}
	return journal.Container{
		ID: id, Running: state.Running, Status: state.Status,
		StartedAt: state.StartedAt, ExitCode: state.ExitCode, OOMKilled: state.OOMKilled,
	}, nil
}

func (d dockerRuntime) InspectMounts(ctx context.Context, id string) (journal.MountInspection, error) {
	seen, err := d.client.InspectMounts(ctx, id)
	if err != nil {
		if errors.Is(err, broker.ErrNotFound) {
			return journal.MountInspection{}, journal.ErrNotFound
		}
		return journal.MountInspection{}, err
	}
	out := journal.MountInspection{Generation: seen.Generation, Mounts: make([]journal.MountView, 0, len(seen.Mounts))}
	for _, mount := range seen.Mounts {
		out.Mounts = append(out.Mounts, journal.MountView{
			Source: mount.Source, Destination: mount.Destination, Propagation: mount.Propagation, RW: mount.RW,
		})
	}
	return out, nil
}

func (d dockerRuntime) InspectResolver(ctx context.Context, id string) (journal.ResolverInspection, error) {
	seen, err := d.client.InspectResolver(ctx, id)
	if err != nil {
		if errors.Is(err, broker.ErrNotFound) {
			return journal.ResolverInspection{}, journal.ErrNotFound
		}
		return journal.ResolverInspection{}, err
	}
	return journal.ResolverInspection{DNS: seen.DNS, Search: seen.Search}, nil
}

func dialLauncher(client *broker.Client) journal.Dial {
	return func(ctx context.Context, containerID string) (journal.Launcher, func(), error) {
		attached, err := client.Attach(ctx, containerID)
		if err != nil {
			return nil, nil, err
		}
		session := launcherclient.New(attached.Stdout, attached.Stdin)
		return sessionLauncher{session}, attached.Close, nil
	}
}

type dockerTerminal struct{ client *broker.Client }

func (d dockerTerminal) StartTerminal(ctx context.Context, spec broker.TerminalSpec) (*broker.TerminalSession, error) {
	return d.client.StartTerminal(ctx, spec)
}

func (d dockerTerminal) InspectTerminal(ctx context.Context, execID string) (broker.TerminalState, error) {
	return d.client.InspectTerminal(ctx, execID)
}

func (d dockerTerminal) ContainerRunning(ctx context.Context, containerID string) (bool, error) {
	state, err := d.client.Inspect(ctx, containerID)
	if err != nil {
		return false, err
	}
	return state.Running, nil
}

type sessionLauncher struct{ session *launcherclient.Session }

func (s sessionLauncher) Hello(ctx context.Context, epoch uint64) (string, error) {
	if _, err := s.session.Hello(ctx, epoch); err != nil {
		return "", err
	}
	return s.session.InstanceID(), nil
}

func (s sessionLauncher) InstanceID() string { return s.session.InstanceID() }

func (s sessionLauncher) Inspect(ctx context.Context, requestID, attemptID string) (journal.AttemptView, error) {
	reply, err := s.session.Inspect(ctx, requestID, attemptID)
	if err != nil {
		if unknownAttempt(err) {
			return journal.AttemptView{}, nil
		}
		return journal.AttemptView{}, err
	}
	if !reply.GetPresent() {
		return journal.AttemptView{}, nil
	}
	view := viewFrom(reply.GetObservation())
	view.Present = true
	return view, nil
}

func (s sessionLauncher) Launch(ctx context.Context, requestID string, cmd journal.Command) (journal.AttemptView, error) {
	env := make([]*launcherv1.EnvVar, 0, len(cmd.Env))
	for _, pair := range cmd.Env {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		env = append(env, &launcherv1.EnvVar{Key: key, Value: value})
	}
	reply, err := s.session.Launch(ctx, requestID, &launcherv1.Launch{
		EnvironmentId: cmd.EnvironmentID, RuntimeGeneration: cmd.Generation, JobId: cmd.JobID,
		AttemptId: cmd.AttemptID, Argv: cmd.Argv, Env: env, WorkingDirectory: cmd.WorkDir,
		Uid: cmd.UID, Gid: cmd.GID, LogMaxBytes: cmd.LogMaxBytes,
	})
	if err != nil {
		return journal.AttemptView{}, err
	}
	view := viewFrom(reply.GetObservation())
	view.Present = true
	return view, nil
}

func (s sessionLauncher) Cancel(ctx context.Context, requestID, attemptID string, graceMS uint64) (journal.AttemptView, error) {
	reply, err := s.session.Cancel(ctx, requestID, attemptID, graceMS)
	if err != nil {
		if unknownAttempt(err) {
			return journal.AttemptView{}, nil
		}
		return journal.AttemptView{}, err
	}
	view := viewFrom(reply.GetObservation())
	view.Present = true
	return view, nil
}

func (s sessionLauncher) ReadLog(ctx context.Context, requestID, attemptID string, offset, maxBytes uint64) ([]byte, uint64, bool, bool, error) {
	reply, err := s.session.ReadLog(ctx, requestID, attemptID, offset, maxBytes)
	if err != nil {
		return nil, 0, false, false, err
	}
	return reply.GetData(), reply.GetNextOffset(), reply.GetComplete(), reply.GetTruncated(), nil
}

func unknownAttempt(err error) bool {
	statusErr, ok := err.(*launcherclient.StatusError)
	return ok && statusErr.Code == launcherv1.ErrorCode_ERROR_CODE_UNKNOWN_ATTEMPT
}

func viewFrom(obs *launcherv1.AttemptObservation) journal.AttemptView {
	if obs == nil {
		return journal.AttemptView{}
	}
	view := journal.AttemptView{
		Phase: phaseName(obs.GetPhase()), GroupEmpty: obs.GetGroupEmpty(), EscapedPIDs: obs.GetEscapedPids(),
	}
	switch exit := obs.GetExit().(type) {
	case *launcherv1.AttemptObservation_ExitCode:
		code := exit.ExitCode
		view.ExitCode = &code
	case *launcherv1.AttemptObservation_TermSignal:
		sig := exit.TermSignal
		view.TermSignal = &sig
	}
	return view
}

func phaseName(phase launcherv1.AttemptPhase) string {
	switch phase {
	case launcherv1.AttemptPhase_ATTEMPT_PHASE_ACCEPTED:
		return lifecyclePhaseAccepted
	case launcherv1.AttemptPhase_ATTEMPT_PHASE_RUNNING:
		return lifecyclePhaseRunning
	case launcherv1.AttemptPhase_ATTEMPT_PHASE_START_FAILED:
		return lifecyclePhaseStartFailed
	case launcherv1.AttemptPhase_ATTEMPT_PHASE_EXITED:
		return lifecyclePhaseExited
	default:
		return ""
	}
}

const (
	lifecyclePhaseAccepted    = "ACCEPTED"
	lifecyclePhaseRunning     = "RUNNING"
	lifecyclePhaseStartFailed = "START_FAILED"
	lifecyclePhaseExited      = "EXITED"
)

type dockerSidecar struct{ client *broker.Client }

func (d dockerSidecar) Create(ctx context.Context, spec journal.SidecarSpec) (string, error) {
	return d.client.CreateSidecar(ctx, broker.SidecarSpec{
		Name: spec.Name, Image: spec.Image, BinaryPath: spec.BinaryPath, CertDir: spec.CertDir,
		Endpoint: spec.Endpoint, Redial: spec.Redial, Network: spec.Network,
		EnvironmentID: spec.EnvironmentID, ProjectID: spec.ProjectID, Generation: spec.Generation, RuntimeID: spec.RuntimeID,
		CPUMillis: spec.CPUMillis, MemoryBytes: spec.MemoryBytes, Pids: spec.Pids,
		CgroupParent: spec.CgroupParent,
	})
}

func (d dockerSidecar) Start(ctx context.Context, id string) error { return d.client.Start(ctx, id) }
func (d dockerSidecar) Stop(ctx context.Context, id string, timeoutSeconds int) error {
	return d.client.Stop(ctx, id, timeoutSeconds)
}
func (d dockerSidecar) Remove(ctx context.Context, id string) error {
	return removeContainer(ctx, d.client, id)
}
func (d dockerSidecar) Inspect(ctx context.Context, id string) (journal.Container, error) {
	state, err := d.client.Inspect(ctx, id)
	if err != nil {
		return journal.Container{}, err
	}
	return journal.Container{ID: id, Running: state.Running, Status: state.Status, Role: broker.RoleSidecar}, nil
}

type certIssuer struct{ auth *supervisor.Authority }

func (c certIssuer) Issue(runtimeID string, generation int64) (journal.CertMaterial, error) {
	issued, err := c.auth.Issue(runtimeID, generation)
	if err != nil {
		return journal.CertMaterial{}, err
	}
	return journal.CertMaterial{Serial: issued.Serial, NotBefore: issued.NotBefore, NotAfter: issued.NotAfter, Dir: issued.Dir}, nil
}

func (c certIssuer) Inspect(runtimeID string, generation int64) (journal.CertMaterial, error) {
	issued, err := c.auth.InspectClient(runtimeID, generation)
	if err != nil {
		if os.IsPermission(err) {
			return journal.CertMaterial{}, err
		}
		return journal.CertMaterial{}, journal.ErrPairUnusable
	}
	return journal.CertMaterial{Serial: issued.Serial, NotBefore: issued.NotBefore, NotAfter: issued.NotAfter, Dir: issued.Dir}, nil
}

func (c certIssuer) Dir(runtimeID string) string { return c.auth.Dir(runtimeID) }
func (c certIssuer) Remove(runtimeID string) error {
	return c.auth.Remove(runtimeID)
}

type supervisorRegistrar struct{ svc *admission.Service }

func (r supervisorRegistrar) Register(ctx context.Context, claim supervisor.Claim) (supervisor.Grant, error) {
	grant, err := r.svc.RegisterSupervisor(ctx, admission.SupervisorClaim{
		EnvironmentID: claim.EnvironmentID, RuntimeID: claim.RuntimeID, Generation: claim.Generation,
		SupervisorInstanceID: claim.SupervisorInstanceID, Serial: claim.Serial,
	})
	if err != nil {
		if errors.Is(err, journal.ErrStale) {
			return supervisor.Grant{}, supervisor.ErrStale
		}
		return supervisor.Grant{}, supervisor.ErrRejected
	}
	return supervisor.Grant{SessionID: grant.SessionID, Epoch: grant.Epoch}, nil
}

func (r supervisorRegistrar) Report(ctx context.Context, runtimeID string, epoch uint64) error {
	err := r.svc.ReportSupervisor(ctx, runtimeID, epoch)
	if errors.Is(err, journal.ErrStale) {
		return supervisor.ErrStale
	}
	return err
}

func (r supervisorRegistrar) Disconnect(ctx context.Context, runtimeID string, epoch uint64) error {
	return r.svc.DisconnectSupervisor(ctx, runtimeID, epoch)
}
