package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

const roleSidecar = "sidecar"

// CertMaterial is one generation certificate the issuer wrote.
type CertMaterial struct {
	Serial    string
	NotBefore time.Time
	NotAfter  time.Time
	Dir       string
}

// ErrPairUnusable means the certificate files were read and cannot be adopted.
var ErrPairUnusable = errors.New("certificate pair is not usable")

// CertIssuer writes, reads, and removes generation certificates. It does not open SQLite.
type CertIssuer interface {
	Issue(runtimeID string, generation int64) (CertMaterial, error)
	Inspect(runtimeID string, generation int64) (CertMaterial, error)
	Dir(runtimeID string) string
	Remove(runtimeID string) error
}

// SidecarSpec is one sidecar container for a runtime generation.
type SidecarSpec struct {
	Name          string
	Image         string
	BinaryPath    string
	CertDir       string
	Endpoint      string
	Redial        string
	Network       string
	EnvironmentID string
	ProjectID     string
	Generation    int64
	RuntimeID     string
	CPUMillis     int64
	MemoryBytes   int64
	Pids          int64
	CgroupParent  string
}

// SidecarRuntime is the Docker effect for the sidecar container.
type SidecarRuntime interface {
	Create(ctx context.Context, spec SidecarSpec) (string, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, timeoutSeconds int) error
	Remove(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (Container, error)
}

func (l *Loop) sidecarEnabled() (bool, error) {
	if l.Policy.SidecarPath == "" {
		return false, nil
	}
	if l.Sidecars == nil || l.Issuer == nil || l.Policy.SidecarImage == "" || l.Policy.ControlEndpoint == "" || l.Policy.ControlNetwork == "" || l.Policy.SidecarRedial <= 0 || l.Policy.SidecarCPU <= 0 || l.Policy.SidecarMemory <= 0 || l.Policy.SidecarPids <= 0 || l.Policy.SidecarCertRenewBefore <= 0 {
		return false, fmt.Errorf("sidecar configuration is incomplete")
	}
	return true, nil
}

func (l *Loop) sidecarSatisfied(enabled bool, runtime sqlcgen.RuntimeInstance) bool {
	if !enabled {
		return true
	}
	return runtime.SidecarContainerID != nil && *runtime.SidecarContainerID != ""
}

func (l *Loop) confirmCreated(ctx context.Context, environmentID string) error {
	if err := l.applyEnv(ctx, environmentID, lifecycle.EnvCreateAuthorized); err != nil {
		return err
	}
	if err := l.applyEnv(ctx, environmentID, lifecycle.EnvCreationConfirmed); err != nil {
		return err
	}
	return l.finishRecreate(ctx, environmentID)
}

func (l *Loop) ensureSidecar(ctx context.Context, env sqlcgen.Environment, runtime *sqlcgen.RuntimeInstance) error {
	enabled, err := l.sidecarEnabled()
	if err != nil || !enabled {
		return err
	}
	dir := l.Issuer.Dir(runtime.ID)
	if runtime.SidecarCertSerial == nil || *runtime.SidecarCertSerial == "" {
		issued, err := l.Issuer.Issue(runtime.ID, runtime.Generation)
		if err != nil {
			return err
		}
		if err := hit("after_sidecar_cert"); err != nil {
			return err
		}
		serial := issued.Serial
		until := issued.NotAfter.UTC().Format(time.RFC3339Nano)
		if err := l.DB.Queries().SetSidecarCertificate(ctx, sqlcgen.SetSidecarCertificateParams{
			SidecarCertSerial: &serial, SidecarCertNotAfter: &until, ID: runtime.ID,
		}); err != nil {
			return err
		}
		runtime.SidecarCertSerial = &serial
		runtime.SidecarCertNotAfter = &until
		dir = issued.Dir
	}
	if runtime.SidecarContainerID != nil && *runtime.SidecarContainerID != "" {
		return nil
	}
	id, err := l.Sidecars.Create(ctx, SidecarSpec{
		Name: "aic-sidecar-" + runtime.ID, Image: l.Policy.SidecarImage, BinaryPath: l.Policy.SidecarPath,
		CertDir: dir, Endpoint: l.Policy.ControlEndpoint, Redial: l.Policy.SidecarRedial.String(),
		Network: l.Policy.ControlNetwork, EnvironmentID: env.ID, ProjectID: env.ProjectID,
		Generation: runtime.Generation, RuntimeID: runtime.ID,
		CPUMillis: l.Policy.SidecarCPU, MemoryBytes: l.Policy.SidecarMemory, Pids: l.Policy.SidecarPids,
		CgroupParent: l.controlParent(),
	})
	if err != nil {
		return err
	}
	if err := hit("after_sidecar_create"); err != nil {
		return err
	}
	return l.rememberSidecar(ctx, runtime, id)
}

func (l *Loop) startSidecar(ctx context.Context, runtime sqlcgen.RuntimeInstance) error {
	enabled, err := l.sidecarEnabled()
	if err != nil || !enabled || runtime.SidecarContainerID == nil || *runtime.SidecarContainerID == "" {
		return err
	}
	seen, err := l.Sidecars.Inspect(ctx, *runtime.SidecarContainerID)
	if err != nil {
		return err
	}
	if seen.Running {
		return nil
	}
	return l.Sidecars.Start(ctx, *runtime.SidecarContainerID)
}

func (l *Loop) stopSidecar(ctx context.Context, runtime sqlcgen.RuntimeInstance, timeoutSeconds int) error {
	if l.Sidecars == nil || runtime.SidecarContainerID == nil || *runtime.SidecarContainerID == "" {
		return nil
	}
	seen, err := l.Sidecars.Inspect(ctx, *runtime.SidecarContainerID)
	if err != nil || !seen.Running {
		return nil
	}
	if err := l.Sidecars.Stop(ctx, *runtime.SidecarContainerID, timeoutSeconds); err != nil {
		return err
	}
	seen, err = l.Sidecars.Inspect(ctx, *runtime.SidecarContainerID)
	if err != nil {
		return err
	}
	if seen.Running {
		return errSidecarRunning
	}
	return nil
}

var errSidecarRunning = errors.New("sidecar still running")

// noteSidecar records a sidecar that is no longer running. It does not start one.
func (l *Loop) noteSidecar(ctx context.Context, runtime sqlcgen.RuntimeInstance) error {
	if l.Sidecars == nil || runtime.SidecarContainerID == nil || *runtime.SidecarContainerID == "" {
		return nil
	}
	seen, err := l.Sidecars.Inspect(ctx, *runtime.SidecarContainerID)
	if err != nil || seen.Running {
		return nil
	}
	sess, err := l.DB.Queries().GetSupervisorSession(ctx, runtime.ID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && sess.Connected != 1) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = l.DB.Queries().DisconnectSupervisorSession(ctx, sqlcgen.DisconnectSupervisorSessionParams{
		UpdatedAt: l.Now().UTC().Format(time.RFC3339Nano), RuntimeInstanceID: runtime.ID, Epoch: sess.Epoch,
	})
	return err
}

func (l *Loop) supervisorReady(ctx context.Context, runtime sqlcgen.RuntimeInstance) (bool, error) {
	if runtime.SidecarCertSerial == nil || *runtime.SidecarCertSerial == "" {
		return true, nil
	}
	valid := false
	if runtime.SidecarCertNotAfter != nil {
		until, err := time.Parse(time.RFC3339Nano, *runtime.SidecarCertNotAfter)
		valid = err == nil && until.After(l.Now())
	}
	sess, err := l.DB.Queries().GetSupervisorSession(ctx, runtime.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return lifecycle.LaunchAllowed(false, valid), nil
	}
	if err != nil {
		return false, err
	}
	return lifecycle.LaunchAllowed(sess.Connected == 1, valid), nil
}

func (l *Loop) rememberWorkload(ctx context.Context, runtime *sqlcgen.RuntimeInstance, id string) error {
	if err := l.DB.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &id, LauncherInstanceID: runtime.LauncherInstanceID, ID: runtime.ID,
	}); err != nil {
		return err
	}
	runtime.ContainerID = &id
	return nil
}

func (l *Loop) rememberSidecar(ctx context.Context, runtime *sqlcgen.RuntimeInstance, id string) error {
	if err := l.DB.Queries().SetSidecarContainer(ctx, sqlcgen.SetSidecarContainerParams{
		SidecarContainerID: &id, ID: runtime.ID,
	}); err != nil {
		return err
	}
	runtime.SidecarContainerID = &id
	return nil
}

func splitRoles(found []Container) (workloads, sidecars []Container) {
	for _, item := range found {
		if item.Role == roleSidecar {
			sidecars = append(sidecars, item)
			continue
		}
		workloads = append(workloads, item)
	}
	return workloads, sidecars
}
