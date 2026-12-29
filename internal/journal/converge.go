package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const (
	labelEnvironment            = "aic.environment_id"
	labelProject                = "aic.project_id"
	labelGeneration             = "aic.generation"
	labelRuntime                = "aic.runtime_id"
	opRecreate                  = "RECREATE"
	verificationDeadlineFinding = "verification deadline passed; outcome not verified"
)

// MountSpec is one bind the broker creates for a runtime.
type MountSpec struct {
	Source   string
	Target   string
	ReadOnly bool
}

// RuntimeSpec is one offline container generation.
type RuntimeSpec struct {
	Name          string
	Image         string
	LauncherPath  string
	EnvironmentID string
	ProjectID     string
	Generation    int64
	RuntimeID     string
	CPUMillis     int64
	MemoryBytes   int64
	Pids          int64
	CgroupParent  string
	Mounts        []MountSpec
	Network       string
	Resolver      string
	Alias         string
}

// Slices names the cgroup parent for a workload or a sidecar.
// WorkloadParent ensures the project slice before it returns the name.
type Slices interface {
	WorkloadParent(ctx context.Context, projectID string) (string, error)
	ControlParent() string
}

// Capacity is the durable runtime charge. Reserve commits the row.
// Advance applies one allocation event and does not call Docker.
// Admitted is true only for an ACTIVE allocation with a current passing verdict.
// Scheduler admits one waiting head per transaction. The loop does not open the queue.
type Scheduler interface {
	Schedule(ctx context.Context) error
}

type Capacity interface {
	ReserveRuntime(ctx context.Context, projectID, environmentID string, generation, cpu, memory, pids, swap int64) error
	Advance(ctx context.Context, environmentID string, generation int64, event lifecycle.AllocEvent) error
	Admitted(ctx context.Context, environmentID string, generation int64) (bool, error)
}

// MountView is one mount read back from the runtime.
type MountView struct {
	Source      string
	Destination string
	Propagation string
	RW          bool
}

// MountInspection is the mount set observed before a runtime starts.
type MountInspection struct {
	Generation string
	Mounts     []MountView
}

// PlannedMount is one entry of a committed mount plan.
type PlannedMount struct {
	Source      string
	Destination string
	BindingID   string
	ResourceID  string
	ReadOnly    bool
	PayloadDev  int64
	PayloadIno  int64
}

// MountPlan is the intent committed before the container is created.
type MountPlan struct {
	Hash   []byte
	Mounts []PlannedMount
}

// Mounts records and checks the mounts of a runtime generation.
type Mounts interface {
	Plan(ctx context.Context, environmentID, runtimeID string) (MountPlan, error)
	CommitPlan(ctx context.Context, runtimeID string, generation int64, plan MountPlan) error
	RecordMounts(ctx context.Context, runtimeID string, generation int64, seen MountInspection) (bool, error)
	MarkUnknown(ctx context.Context, runtimeID string) error
	MountsVerified(ctx context.Context, runtimeID string) (bool, error)
	NoteDetached(ctx context.Context, runtimeID string) error
	ReleaseEnvironment(ctx context.Context, environmentID string) error
	FinishRevokes(ctx context.Context) error
	Reconcile(ctx context.Context) error
	JobIdentity(ctx context.Context, projectID string) (uid, gid uint32, ok bool, err error)
}

// Container is a Docker identity the loop has inspected.
type Container struct {
	ID      string
	Running bool
	Status  string
	Role    string
	// StartedAt is the last start the runtime reports. It is not parsed.
	StartedAt string
	ExitCode  int
	OOMKilled bool
}

// Runtime is the Docker effect. Create is called only after a lookup shows absence.
type Runtime interface {
	ImageID(ctx context.Context, ref string) (string, error)
	Create(ctx context.Context, spec RuntimeSpec) (string, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, timeoutSeconds int) error
	FindByLabels(ctx context.Context, labels map[string]string) ([]Container, error)
	Remove(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (Container, error)
	InspectMounts(ctx context.Context, id string) (MountInspection, error)
	InspectResolver(ctx context.Context, id string) (ResolverInspection, error)
}

// ResolverInspection is the DNS and search list observed before a runtime starts.
type ResolverInspection struct {
	DNS    []string
	Search []string
}

// AttemptView is launcher evidence, without a protobuf dependency on the caller.
type AttemptView struct {
	Present     bool
	Phase       string
	GroupEmpty  bool
	EscapedPIDs []int32
	ExitCode    *int32
	TermSignal  *int32
}

// Command is one launch. The attempt id is the log name.
type Command struct {
	Argv          []string
	Env           []string
	WorkDir       string
	UID           uint32
	GID           uint32
	LogMaxBytes   uint64
	AttemptID     string
	EnvironmentID string
	JobID         string
	Generation    uint64
}

// Launcher is one attached control session.
type Launcher interface {
	Hello(ctx context.Context, epoch uint64) (instanceID string, err error)
	InstanceID() string
	Inspect(ctx context.Context, requestID, attemptID string) (AttemptView, error)
	Launch(ctx context.Context, requestID string, cmd Command) (AttemptView, error)
	Cancel(ctx context.Context, requestID, attemptID string, graceMS uint64) (AttemptView, error)
	ReadLog(ctx context.Context, requestID, attemptID string, offset, maxBytes uint64) ([]byte, uint64, bool, bool, error)
}

// Dial attaches to a running container and returns a launcher session.
type Dial func(ctx context.Context, containerID string) (Launcher, func(), error)

// Policy is the daemon configuration the loop applies. It does not choose defaults.
type Policy struct {
	JobCancel    time.Duration
	RuntimeStop  time.Duration
	Verify       time.Duration
	UID          uint32
	GID          uint32
	LauncherPath string

	SidecarPath            string
	SidecarImage           string
	SidecarCPU             int64
	SidecarMemory          int64
	SidecarPids            int64
	SidecarRedial          time.Duration
	SidecarCertRenewBefore time.Duration
	ControlEndpoint        string
	ControlNetwork         string
}

// Loop reconciles desired environment state with Docker and the launcher.
type Loop struct {
	DB *store.DB
	// BootID identifies the current host boot.
	BootID        string
	Runtime       Runtime
	Sidecars      SidecarRuntime
	Issuer        CertIssuer
	Dial          Dial
	Now           func() time.Time
	NewID         func() string
	Policy        Policy
	Mounts        Mounts
	Slices        Slices
	Capacity      Capacity
	Cgroups       Cgroups
	Scheduler     Scheduler
	NetworkAdmit  func(ctx context.Context, environmentID string, generation int64) (bool, error)
	NetworkPolicy func(ctx context.Context, environmentID string, generation int64) (bool, error)
	NetworkOf     func(ctx context.Context, environmentID string, generation int64) (string, error)
	AliasOf       func(ctx context.Context, environmentID string, generation int64) (string, error)
	// Resolver is the approved upstream every workload container must carry.
	Resolver    string
	Endpoints   EndpointInspector
	Attachments AttachmentRetirer
	Exposures   ExposureRetirer
	wait        map[string]time.Time
}

// AttachmentRetirer releases one runtime generation's network identity after
// the container is verified absent. A reused Docker address cannot be recorded
// while the previous attachment still holds it.
type AttachmentRetirer interface {
	RetireRuntime(ctx context.Context, environmentID, runtimeID string, generation int64) error
}

// ExposureRetirer is ADR-0002 step 1. It returns true only after gateway
// references are gone or the gateway has been fenced.
type ExposureRetirer interface {
	RetireEnvironment(ctx context.Context, envID string, runtimeGen int64, mode string, deadline time.Time) (bool, error)
}

// Pass runs one reconciliation of every environment.
func (l *Loop) Pass(ctx context.Context) error {
	if l.Now == nil {
		l.Now = time.Now
	}
	if l.NewID == nil {
		l.NewID = newID
	}
	closed, err := l.DB.Closed(ctx)
	if err != nil {
		return err
	}
	if closed {
		return nil
	}
	var errs []error
	if err := l.renewSidecarCertificates(ctx); err != nil {
		errs = append(errs, err)
	}
	if l.Mounts != nil {
		if err := l.Mounts.Reconcile(ctx); err != nil {
			return err
		}
		if err := l.Mounts.FinishRevokes(ctx); err != nil {
			return err
		}
	}
	if l.Scheduler != nil {
		if err := l.Scheduler.Schedule(ctx); err != nil {
			return err
		}
	}
	envs, err := l.DB.Queries().ListEnvironments(ctx)
	if err != nil {
		return err
	}
	for _, env := range envs {
		if err := l.one(ctx, env); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *Loop) one(ctx context.Context, env sqlcgen.Environment) error {
	if env.DesiredState == lifecycle.DesiredDeleted && env.ObservedState == string(lifecycle.EnvAbsent) {
		return nil
	}
	runtime, hasRuntime, err := l.latest(ctx, env.ID)
	if err != nil {
		return err
	}
	job, hasJob, err := l.activeJob(ctx, env.ID)
	if err != nil {
		return err
	}
	recreate, err := l.recreateOpen(ctx, env.ID)
	if err != nil {
		return err
	}
	var found []Container
	sidecarRunning := false
	if hasRuntime {
		found, err = l.Runtime.FindByLabels(ctx, identityLabels(env, runtime))
		if err != nil {
			return l.markUnknown(ctx, env)
		}
		workloads, sidecars := splitRoles(found)
		if len(workloads) > 1 || len(sidecars) > 1 {
			return l.markUnknown(ctx, env)
		}
		sidecarRunning = len(sidecars) == 1 && sidecars[0].Running
		if (runtime.ContainerID == nil || *runtime.ContainerID == "") && len(workloads) == 1 {
			if err := l.rememberWorkload(ctx, &runtime, workloads[0].ID); err != nil {
				return err
			}
		}
		if (runtime.SidecarContainerID == nil || *runtime.SidecarContainerID == "") && len(sidecars) == 1 {
			if err := l.rememberSidecar(ctx, &runtime, sidecars[0].ID); err != nil {
				return err
			}
		}
	}
	if done, err := l.settleEnded(ctx, env, runtime, job, hasJob); err != nil || done {
		return err
	}
	if env.ObservedState == string(lifecycle.EnvRunning) {
		if err := l.noteSidecar(ctx, runtime); err != nil {
			return err
		}
	}
	// A runtime that ended by itself left its sidecar running.
	if sidecarRunning && !recreate && env.DesiredState == lifecycle.DesiredStopped && env.ObservedState == string(lifecycle.EnvStopped) {
		if err := l.stopSidecar(ctx, runtime, int(l.Policy.RuntimeStop/time.Second)); err != nil && !errors.Is(err, errSidecarRunning) {
			return err
		}
	}
	action := lifecycle.NextRuntimeAction(env.DesiredState, lifecycle.EnvState(env.ObservedState), lifecycle.JobState(job.Status), hasJob)
	if recreate {
		action = recreateAction(env, hasRuntime, hasJob)
	}
	if l.Exposures != nil && (env.DesiredState == lifecycle.DesiredStopped || env.DesiredState == lifecycle.DesiredDeleted || recreate) {
		if action == lifecycle.ActionResolveJob || action == lifecycle.ActionStop || action == lifecycle.ActionRemove || recreate {
			done, err := l.retireExposures(ctx, env, runtime, hasRuntime)
			if err != nil {
				return err
			}
			if !done {
				return nil
			}
		}
	}
	switch action {
	case lifecycle.ActionCreate:
		return l.create(ctx, env, runtime, hasRuntime, found)
	case lifecycle.ActionStart:
		return l.start(ctx, env, runtime)
	case lifecycle.ActionLaunch:
		return l.launch(ctx, env, runtime, job)
	case lifecycle.ActionResolveJob:
		return l.resolve(ctx, env, runtime, job)
	case lifecycle.ActionStop:
		return l.stop(ctx, env, runtime)
	case lifecycle.ActionRemove:
		return l.remove(ctx, env, runtime)
	case lifecycle.ActionInspect:
		if env.ObservedState == string(lifecycle.EnvCreating) && (env.DesiredState == lifecycle.DesiredStopped || env.DesiredState == lifecycle.DesiredDeleted) {
			return l.resolveCreatingStop(ctx, env, runtime, hasRuntime, found)
		}
		return l.inspect(ctx, env, runtime, hasRuntime)
	}
	// Desired RUNNING and observed RUNNING is not a runtime mutation.
	// A non-terminal job is still inspected. Cancellation is delivered
	// without stopping the runtime.
	if hasJob && env.ObservedState == string(lifecycle.EnvRunning) {
		switch lifecycle.JobState(job.Status) {
		case lifecycle.JobCanceling:
			return l.resolve(ctx, env, runtime, job)
		case lifecycle.JobRunning:
			return l.observe(ctx, env, runtime, job)
		}
	}
	return nil
}

// observe reads the attempt the launcher already has. It does not launch.
func (l *Loop) observe(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, job sqlcgen.Job) error {
	if runtime.ContainerID == nil || *runtime.ContainerID == "" || l.Dial == nil {
		return nil
	}
	attempt, err := l.DB.Queries().GetAttemptByJob(ctx, job.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	launcher, closeSession, err := l.Dial(ctx, *runtime.ContainerID)
	if err != nil {
		return err
	}
	defer closeSession()
	if err := l.hello(ctx, ctx, runtime, launcher); err != nil {
		return err
	}
	if runtime.LauncherInstanceID != nil && *runtime.LauncherInstanceID != "" && launcher.InstanceID() != *runtime.LauncherInstanceID {
		return nil
	}
	view, err := launcher.Inspect(ctx, l.NewID(), attempt.ID)
	if err != nil {
		return err
	}
	if !view.Present {
		return nil
	}
	return l.applyLauncher(ctx, job, "", view)
}

func recreateAction(env sqlcgen.Environment, hasRuntime, hasJob bool) lifecycle.RuntimeAction {
	if !hasRuntime || env.ObservedState == string(lifecycle.EnvAbsent) {
		return lifecycle.ActionCreate
	}
	if hasJob {
		return lifecycle.ActionResolveJob
	}
	if env.ObservedState == string(lifecycle.EnvStopped) {
		return lifecycle.ActionRemove
	}
	return lifecycle.ActionStop
}

func (l *Loop) create(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, hasRuntime bool, found []Container) error {
	if err := l.requireOpen(ctx); err != nil {
		return err
	}
	workloads, sidecars := splitRoles(found)
	if len(workloads) > 1 || len(sidecars) > 1 {
		return l.markUnknown(ctx, env)
	}
	enabled, err := l.sidecarEnabled()
	if err != nil {
		return err
	}
	if len(workloads) > 0 && l.sidecarSatisfied(enabled, runtime) {
		if err := l.verifyCgroup(ctx, env, runtime); err != nil && !errors.Is(err, ErrCgroupAbsent) {
			return err
		}
		id := ""
		if runtime.ContainerID != nil {
			id = *runtime.ContainerID
		}
		return l.finishCreate(ctx, env, runtime, id)
	}
	if env.DesiredImage == nil || env.DesiredCpuMillis == nil || env.DesiredMemoryBytes == nil || env.DesiredPids == nil {
		return nil
	}
	if len(workloads) == 0 {
		queued, err := l.runtimeQueued(ctx, env.ID)
		if err != nil {
			return err
		}
		if queued {
			return nil
		}
		imageID, err := l.Runtime.ImageID(ctx, *env.DesiredImage)
		if err != nil {
			return err
		}
		// Reuse this instance only when Docker create has not run and the generation
		// is still uncharged or charged. A RELEASED row is terminal, so create
		// allocates the next generation and chargeRuntime charges that one.
		allocateNext := !hasRuntime || (runtime.ContainerID != nil && *runtime.ContainerID != "")
		if !allocateNext {
			row, rowErr := l.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
				EnvironmentID: env.ID, RuntimeGeneration: runtime.Generation,
			})
			if rowErr != nil && !errors.Is(rowErr, sql.ErrNoRows) {
				return rowErr
			}
			if rowErr == nil && row.State == string(lifecycle.AllocReleased) {
				allocateNext = true
			}
		}
		if allocateNext {
			runtime, err = l.allocate(ctx, env)
			if err != nil {
				return err
			}
		}
		if err := l.ensureConfig(ctx, runtime.ID, *env.DesiredImage, imageID, *env.DesiredCpuMillis, *env.DesiredMemoryBytes, *env.DesiredPids); err != nil {
			return err
		}
		mounts, err := l.commitMounts(ctx, env, runtime)
		if err != nil {
			if errors.Is(err, ErrFenced) {
				return nil
			}
			return err
		}
		if err := l.applyEnv(ctx, env.ID, lifecycle.EnvCreateAuthorized); err != nil {
			return err
		}
		if err := l.chargeRuntime(ctx, env, runtime); err != nil {
			return err
		}
		parent, err := l.workloadParent(ctx, env.ProjectID)
		if err != nil {
			return err
		}
		var networkName, alias string
		if l.NetworkOf != nil {
			networkName, err = l.NetworkOf(ctx, env.ID, runtime.Generation)
			if err != nil {
				return err
			}
		}
		if l.AliasOf != nil {
			alias, err = l.AliasOf(ctx, env.ID, runtime.Generation)
			if err != nil {
				return err
			}
		}
		if networkName != "" && l.NetworkPolicy != nil {
			ok, err := l.NetworkPolicy(ctx, env.ID, runtime.Generation)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
		containerID, err := l.Runtime.Create(ctx, RuntimeSpec{
			Name: "aic-" + runtime.ID, Image: *env.DesiredImage, LauncherPath: l.Policy.LauncherPath,
			EnvironmentID: env.ID, ProjectID: env.ProjectID, Generation: runtime.Generation, RuntimeID: runtime.ID,
			CPUMillis: *env.DesiredCpuMillis, MemoryBytes: *env.DesiredMemoryBytes, Pids: *env.DesiredPids,
			CgroupParent: parent, Mounts: mounts, Network: networkName, Resolver: l.Resolver, Alias: alias,
		})
		if err != nil {
			return err
		}
		if err := hit("after_docker_create"); err != nil {
			return err
		}
		if err := l.rememberWorkload(ctx, &runtime, containerID); err != nil {
			return err
		}
	} else if _, err := l.commitMounts(ctx, env, runtime); err != nil {
		if errors.Is(err, ErrFenced) {
			return nil
		}
		return err
	}
	if err := l.applyEnv(ctx, env.ID, lifecycle.EnvCreateAuthorized); err != nil {
		return err
	}
	if err := l.verifyMounts(ctx, env, runtime); err != nil {
		return err
	}
	if err := l.verifyCgroup(ctx, env, runtime); err != nil && !errors.Is(err, ErrCgroupAbsent) {
		return err
	}
	if err := l.ensureSidecar(ctx, env, &runtime); err != nil {
		return err
	}
	containerID := ""
	if runtime.ContainerID != nil {
		containerID = *runtime.ContainerID
	}
	return l.finishCreate(ctx, env, runtime, containerID)
}

func (l *Loop) reserveSuccessor(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	open, err := l.recreateOpen(ctx, env.ID)
	if err != nil || !open {
		return err
	}
	latest, ok, err := l.latest(ctx, env.ID)
	if err != nil {
		return err
	}
	if !ok || latest.Generation <= runtime.Generation {
		latest, err = l.allocate(ctx, env)
		if err != nil {
			return err
		}
	}
	return l.chargeRuntime(ctx, env, latest)
}

// ReconcileAllocations compares charged rows with Docker before new work is admitted.
func (l *Loop) ReconcileAllocations(ctx context.Context) error {
	if l.Capacity == nil || l.DB == nil {
		return nil
	}
	rows, err := l.DB.Queries().ListChargedRuntimeAllocations(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		seen := lifecycle.Observation{}
		if l.Runtime != nil {
			found, err := l.Runtime.FindByLabels(ctx, map[string]string{
				labelEnvironment: row.EnvironmentID,
				labelGeneration:  strconv.FormatInt(row.RuntimeGeneration, 10),
			})
			if err != nil {
				seen.Failed = true
			} else {
				for _, item := range found {
					if item.Role == "" || item.Role == "workload" {
						seen.Matches++
					}
				}
			}
		}
		event, ok := lifecycle.ClassifyObservation(lifecycle.AllocState(row.State), seen)
		if !ok {
			continue
		}
		if err := l.Capacity.Advance(ctx, row.EnvironmentID, row.RuntimeGeneration, event); err != nil {
			return err
		}
		if seen.Matches > 1 && event == lifecycle.AllocAmbiguous {
			if err := l.Capacity.Advance(ctx, row.EnvironmentID, row.RuntimeGeneration, lifecycle.AllocMismatch); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Loop) chargeRuntime(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.Capacity == nil || env.DesiredCpuMillis == nil || env.DesiredMemoryBytes == nil || env.DesiredPids == nil {
		return nil
	}
	if err := l.Capacity.ReserveRuntime(ctx, env.ProjectID, env.ID, runtime.Generation, *env.DesiredCpuMillis, *env.DesiredMemoryBytes, *env.DesiredPids, 0); err != nil {
		return err
	}
	if err := hit("after_allocation_commit"); err != nil {
		return err
	}
	return l.Capacity.Advance(ctx, env.ID, runtime.Generation, lifecycle.AllocExecute)
}

func (l *Loop) workloadParent(ctx context.Context, projectID string) (string, error) {
	if l.Slices == nil {
		return "", nil
	}
	parent, err := l.Slices.WorkloadParent(ctx, projectID)
	if err != nil {
		return "", err
	}
	if err := hit("after_slice_ensure"); err != nil {
		return "", err
	}
	return parent, nil
}

func (l *Loop) controlParent() string {
	if l.Slices == nil {
		return ""
	}
	return l.Slices.ControlParent()
}

func (l *Loop) commitMounts(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) ([]MountSpec, error) {
	if l.Mounts == nil {
		return nil, nil
	}
	plan, err := l.Mounts.Plan(ctx, env.ID, runtime.ID)
	if err != nil {
		return nil, err
	}
	if err := l.Mounts.CommitPlan(ctx, runtime.ID, runtime.Generation, plan); err != nil {
		return nil, err
	}
	if err := hit("after_storage_intent_commit"); err != nil {
		return nil, err
	}
	specs := make([]MountSpec, 0, len(plan.Mounts))
	for _, mount := range plan.Mounts {
		specs = append(specs, MountSpec{Source: mount.Source, Target: mount.Destination, ReadOnly: mount.ReadOnly})
	}
	return specs, nil
}

func (l *Loop) verifyMounts(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.Mounts == nil {
		return nil
	}
	ok, err := l.Mounts.MountsVerified(ctx, runtime.ID)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	if runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return nil
	}
	if err := hit("after_mount_create_before_inspect"); err != nil {
		return err
	}
	seen, err := l.Runtime.InspectMounts(ctx, *runtime.ContainerID)
	if err != nil {
		_ = l.Mounts.MarkUnknown(ctx, runtime.ID)
		return l.failMount(ctx, env, runtime)
	}
	if err := hit("after_mount_inspect_before_commit"); err != nil {
		return err
	}
	match, err := l.Mounts.RecordMounts(ctx, runtime.ID, runtime.Generation, seen)
	if err != nil {
		return err
	}
	if !match {
		_ = l.Mounts.MarkUnknown(ctx, runtime.ID)
		return l.failMount(ctx, env, runtime)
	}
	return nil
}

func (l *Loop) failMount(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if err := l.applyEnv(ctx, env.ID, lifecycle.EnvDefinitiveFailure); err != nil {
		return err
	}
	if runtime.ContainerID != nil && *runtime.ContainerID != "" {
		if err := l.Runtime.Remove(ctx, *runtime.ContainerID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if err := l.absent(ctx, env, runtime); err != nil {
		return err
	}
	if err := l.Mounts.NoteDetached(ctx, runtime.ID); err != nil {
		return err
	}
	if err := l.retireAttachment(ctx, env, runtime); err != nil {
		return err
	}
	return errors.New("mount inspection did not match the plan")
}

func (l *Loop) absent(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if runtime.ContainerID != nil && *runtime.ContainerID != "" {
		_, err := l.Runtime.Inspect(ctx, *runtime.ContainerID)
		if err == nil {
			return errors.New("container still present")
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	found, err := l.Runtime.FindByLabels(ctx, identityLabels(env, runtime))
	if err != nil {
		return err
	}
	if len(found) != 0 {
		return errors.New("labeled container still present")
	}
	return nil
}

func (l *Loop) start(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if err := l.requireOpen(ctx); err != nil {
		return err
	}
	if runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return nil
	}
	if l.Mounts != nil {
		ok, err := l.Mounts.MountsVerified(ctx, runtime.ID)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	seen, err := l.Runtime.Inspect(ctx, *runtime.ContainerID)
	if errors.Is(err, ErrNotFound) {
		return l.noteEnded(ctx, env, runtime, reasonMissing)
	}
	if err != nil {
		return l.markUnknown(ctx, env)
	}
	if !seen.Running {
		allowed, err := l.startAllowed(ctx, env, runtime, seen)
		if err != nil {
			return err
		}
		if !allowed && env.ObservedState == string(lifecycle.EnvStarting) {
			return l.recordEnded(ctx, env, runtime, endedReason(seen, false))
		}
		if released, err := l.releaseEnded(ctx, env, runtime); err != nil || !released || !allowed {
			return err
		}
		// The saved policy may be from before a host reboot. An environment
		// with no network is always ready.
		if l.NetworkPolicy != nil {
			ready, err := l.NetworkPolicy(ctx, env.ID, runtime.Generation)
			if err != nil || !ready {
				return err
			}
		}
		if err := l.requireResolver(ctx, env, runtime); err != nil {
			if errors.Is(err, errStartHeld) {
				return nil
			}
			return err
		}
	}
	if err := l.applyEnv(ctx, env.ID, lifecycle.EnvStartupAuthorized); err != nil {
		return err
	}
	if !seen.Running {
		if err := l.recordStart(ctx, env, &runtime, seen); err != nil {
			return err
		}
		if err := l.Runtime.Start(ctx, *runtime.ContainerID); err != nil {
			return err
		}
	}
	if err := l.recordConnectedEndpoint(ctx, env, runtime); err != nil {
		return err
	}
	if err := l.startSidecar(ctx, runtime); err != nil {
		return err
	}
	launcher, closeSession, err := l.Dial(ctx, *runtime.ContainerID)
	if err != nil {
		return err
	}
	defer closeSession()
	if err := l.hello(ctx, ctx, runtime, launcher); err != nil {
		return err
	}
	seen, err = l.Runtime.Inspect(ctx, *runtime.ContainerID)
	if err != nil {
		return l.markUnknown(ctx, env)
	}
	if !seen.Running {
		return nil
	}
	if err := l.verifyCgroup(ctx, env, runtime); err != nil {
		return err
	}
	return l.applyEnv(ctx, env.ID, lifecycle.EnvReadinessConfirmed)
}

// requireResolver refuses a start whose container DNS is not the approved
// resolver with no host search domains. An inspect error stays unknown.
func (l *Loop) requireResolver(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.Resolver == "" {
		return nil
	}
	seen, err := l.Runtime.InspectResolver(ctx, *runtime.ContainerID)
	if errors.Is(err, ErrNotFound) {
		if noteErr := l.noteEnded(ctx, env, runtime, reasonMissing); noteErr != nil {
			return noteErr
		}
		return errStartHeld
	}
	if err != nil {
		if unknownErr := l.markUnknown(ctx, env); unknownErr != nil {
			return unknownErr
		}
		return errStartHeld
	}
	if resolverMatches(l.Resolver, seen) {
		return nil
	}
	if err := l.recordEnded(ctx, env, runtime, reasonResolver); err != nil {
		return err
	}
	return errStartHeld
}

func resolverMatches(want string, seen ResolverInspection) bool {
	if len(seen.DNS) != 1 || seen.DNS[0] != want {
		return false
	}
	return len(seen.Search) == 1 && seen.Search[0] == "."
}

func (l *Loop) launch(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, job sqlcgen.Job) error {
	if err := l.requireOpen(ctx); err != nil {
		return err
	}
	if runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return nil
	}
	ready, err := l.supervisorReady(ctx, runtime)
	if err != nil {
		return err
	}
	if !ready {
		return nil
	}
	if l.Mounts != nil {
		ok, err := l.Mounts.MountsVerified(ctx, runtime.ID)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	if l.Capacity != nil {
		if l.Cgroups != nil {
			if err := l.verifyCgroup(ctx, env, runtime); err != nil {
				if errors.Is(err, ErrCgroupAbsent) {
					return nil
				}
				return err
			}
		}
		ok, err := l.Capacity.Admitted(ctx, env.ID, runtime.Generation)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	spec, ok := decodeLaunch(job.LaunchSpec)
	if !ok {
		kind := lifecycle.JobPreparationFailed
		if job.Status == string(lifecycle.JobStarting) {
			kind = lifecycle.JobLaunchFailed
		}
		return l.applyJob(ctx, job, kind, nil)
	}
	// A STARTING job is authorized only together with its attempt row.
	// Launch is called with that attempt id, so a missing row was never dispatched.
	if job.Status == string(lifecycle.JobStarting) {
		_, err := l.DB.Queries().GetAttemptByJob(ctx, job.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return l.applyJob(ctx, job, lifecycle.JobLaunchFailed, nil)
		}
		if err != nil {
			return err
		}
	}
	launcher, closeSession, err := l.Dial(ctx, *runtime.ContainerID)
	if err != nil {
		return err
	}
	defer closeSession()
	if err := l.hello(ctx, ctx, runtime, launcher); err != nil {
		return err
	}
	// A different launcher instance is not this runtime's session. Do not
	// authorize a launch that this pass will not deliver.
	if runtime.LauncherInstanceID != nil && *runtime.LauncherInstanceID != "" && launcher.InstanceID() != *runtime.LauncherInstanceID {
		return nil
	}
	// Admission stays pending until the network is ready. Marking STARTING
	// first would hold the environment's one job slot without a launch.
	if l.NetworkAdmit != nil {
		ok, err := l.NetworkAdmit(ctx, env.ID, runtime.Generation)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	attempt, err := l.ensureAttempt(ctx, job, runtime.Generation)
	if errors.Is(err, ErrAttemptMissing) && job.Status == string(lifecycle.JobStarting) {
		return l.applyJob(ctx, job, lifecycle.JobLaunchFailed, nil)
	}
	if err != nil {
		return err
	}
	if err := hit("after_attempt_commit"); err != nil {
		return err
	}
	view, err := launcher.Inspect(ctx, l.NewID(), attempt.ID)
	if err != nil {
		return err
	}
	if !view.Present {
		envPairs := make([]string, 0, len(spec.GetEnv()))
		for _, item := range spec.GetEnv() {
			envPairs = append(envPairs, item.GetKey()+"="+item.GetValue())
		}
		var logMax uint64
		if job.LogMaxBytes != nil {
			logMax = uint64(*job.LogMaxBytes)
		}
		uid, gid := l.Policy.UID, l.Policy.GID
		if l.Mounts != nil {
			projectUID, projectGID, ok, err := l.Mounts.JobIdentity(ctx, env.ProjectID)
			if err != nil {
				return err
			}
			if ok {
				uid, gid = projectUID, projectGID
			}
		}
		view, err = launcher.Launch(ctx, l.NewID(), Command{
			Argv: spec.GetArgv(), Env: envPairs, WorkDir: spec.GetWorkingDirectory(),
			UID: uid, GID: gid, LogMaxBytes: logMax,
			AttemptID: attempt.ID, EnvironmentID: env.ID, JobID: job.ID, Generation: uint64(runtime.Generation),
		})
		if err != nil {
			return err
		}
		if err := hit("after_launch_dispatch"); err != nil {
			return err
		}
	}
	return l.applyLauncher(ctx, job, "", view)
}

func (l *Loop) resolve(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, job sqlcgen.Job) error {
	if l.wait != nil {
		if until, ok := l.wait[job.ID]; ok && l.Now().Before(until) {
			return nil
		}
	}
	term, termErr := l.DB.Queries().GetTerminationByJob(ctx, job.ID)
	if termErr != nil && !errors.Is(termErr, sql.ErrNoRows) {
		return termErr
	}
	reason := ""
	if termErr == nil {
		reason = term.Reason
	}
	attempt, attemptErr := l.DB.Queries().GetAttemptByJob(ctx, job.ID)
	if errors.Is(attemptErr, sql.ErrNoRows) {
		return l.applyJob(ctx, job, lifecycle.JobCancelPrevention, nil)
	}
	if attemptErr != nil {
		return attemptErr
	}
	if runtime.ContainerID == nil || l.Dial == nil {
		return nil
	}
	// The launcher call is bounded by the job-cancel deadline already stored
	// for this termination. A paused or silent launcher must not sit in Dial
	// or Cancel forever, or the container-stop fallback never runs.
	callCtx, cancelCall := l.cancelCallContext(ctx, term, termErr == nil)
	defer cancelCall()
	launcher, closeSession, err := l.Dial(callCtx, *runtime.ContainerID)
	if err != nil {
		return l.cancelByContainerStop(ctx, env, runtime, job)
	}
	defer closeSession()
	if err := l.hello(ctx, callCtx, runtime, launcher); err != nil {
		return l.cancelByContainerStop(ctx, env, runtime, job)
	}
	if runtime.LauncherInstanceID != nil && launcher.InstanceID() != *runtime.LauncherInstanceID {
		return l.noteDeadline(ctx, job, attempt.ID, term, termErr == nil)
	}
	grace := l.Policy.JobCancel.Milliseconds()
	if grace < 0 {
		grace = 0
	}
	view, err := launcher.Cancel(callCtx, l.NewID(), attempt.ID, uint64(grace))
	if err != nil {
		return l.cancelByContainerStop(ctx, env, runtime, job)
	}
	if err := l.applyLauncher(ctx, job, reason, view); err != nil {
		return err
	}
	if !view.GroupEmpty && l.cancelGraceElapsed(term, termErr == nil) {
		if err := l.cancelByContainerStop(ctx, env, runtime, job); err != nil {
			return err
		}
	}
	return l.noteDeadline(ctx, job, attempt.ID, term, termErr == nil)
}

// cancelByContainerStop is the workload-only fallback when the launcher cannot
// show an empty process group. It does not stop the sidecar and it does not
// change the environment's desired state. An inspection that still shows the
// container running leaves the job CANCELING and the allocation charged.
func (l *Loop) cancelByContainerStop(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, job sqlcgen.Job) error {
	if runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return nil
	}
	found, err := l.Runtime.FindByLabels(ctx, identityLabels(env, runtime))
	if err != nil {
		return nil
	}
	matched := false
	for _, container := range found {
		if container.Role == roleSidecar {
			continue
		}
		if container.ID == *runtime.ContainerID {
			matched = true
			break
		}
	}
	if !matched {
		return nil
	}
	// A container that already ended was not ended by this cancellation (FR-26).
	// The next pass resolves the job from recovery evidence.
	seen, err := l.Runtime.Inspect(ctx, *runtime.ContainerID)
	if err != nil || !seen.Running {
		return nil
	}
	seconds := int(l.Policy.RuntimeStop / time.Second)
	if err := l.Runtime.Stop(ctx, *runtime.ContainerID, seconds); err != nil {
		return nil
	}
	seen, err = l.Runtime.Inspect(ctx, *runtime.ContainerID)
	if err != nil || seen.Running {
		return nil
	}
	return l.applyJob(ctx, job, lifecycle.JobCancelTermination, nil)
}

// cancelCallContext bounds the launcher dial and Cancel by the termination
// deadline. The deadline is the configured job-cancel grace, not a new duration.
func (l *Loop) cancelCallContext(ctx context.Context, term sqlcgen.Termination, haveTerm bool) (context.Context, context.CancelFunc) {
	if !haveTerm || l.Now == nil {
		return ctx, func() {}
	}
	deadline, err := time.Parse(time.RFC3339Nano, term.JobCancelDeadline)
	if err != nil {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, deadline)
}

func (l *Loop) cancelGraceElapsed(term sqlcgen.Termination, haveTerm bool) bool {
	if !haveTerm || l.Now == nil {
		return false
	}
	deadline, err := time.Parse(time.RFC3339Nano, term.JobCancelDeadline)
	if err != nil {
		return false
	}
	return !l.Now().Before(deadline)
}

func (l *Loop) stop(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if runtime.ContainerID == nil {
		return nil
	}
	current, err := l.DB.Queries().GetEnvironment(ctx, env.ID)
	if err != nil {
		return err
	}
	if current.ObservedState == string(lifecycle.EnvRunning) {
		if err := l.applyEnv(ctx, env.ID, lifecycle.EnvStopAuthorized); err != nil {
			return err
		}
	}
	seconds := int(l.Policy.RuntimeStop / time.Second)
	if err := l.stopSidecar(ctx, runtime, seconds); err != nil {
		if errors.Is(err, errSidecarRunning) {
			return nil
		}
		return err
	}
	if err := l.Runtime.Stop(ctx, *runtime.ContainerID, seconds); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	seen, err := l.Runtime.Inspect(ctx, *runtime.ContainerID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return l.markUnknown(ctx, env)
	}
	if seen.Running {
		return nil
	}
	if err := l.releaseEndpoint(ctx, env, runtime); err != nil {
		return err
	}
	return l.applyEnv(ctx, env.ID, lifecycle.EnvRuntimeStopped)
}

// remove deletes the runtime's containers. An earlier pass may have removed them
// before a crash, so ErrNotFound is not a failure here. absent verifies it.
func (l *Loop) remove(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if err := l.requireOpen(ctx); err != nil {
		return err
	}
	if l.Capacity != nil {
		if err := l.reserveSuccessor(ctx, env, runtime); err != nil {
			return err
		}
		if err := l.Capacity.Advance(ctx, env.ID, runtime.Generation, lifecycle.AllocRetire); err != nil {
			return err
		}
		if err := hit("after_release_intent_before_remove"); err != nil {
			return err
		}
	}
	if runtime.SidecarContainerID != nil && *runtime.SidecarContainerID != "" && l.Sidecars != nil {
		if err := l.Sidecars.Remove(ctx, *runtime.SidecarContainerID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if l.Issuer != nil && runtime.SidecarCertSerial != nil && *runtime.SidecarCertSerial != "" {
		if err := l.Issuer.Remove(runtime.ID); err != nil {
			return err
		}
	}
	if runtime.ContainerID != nil && *runtime.ContainerID != "" {
		if err := l.Runtime.Remove(ctx, *runtime.ContainerID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if l.Capacity != nil {
		if err := l.absent(ctx, env, runtime); err != nil {
			return err
		}
		if err := hit("after_absence_verify_before_released"); err != nil {
			return err
		}
		if err := l.Capacity.Advance(ctx, env.ID, runtime.Generation, lifecycle.AllocReleasedEv); err != nil {
			return err
		}
	}
	if l.Mounts != nil {
		if err := l.absent(ctx, env, runtime); err != nil {
			return err
		}
		if err := l.Mounts.NoteDetached(ctx, runtime.ID); err != nil {
			return err
		}
		if err := hit("after_detach_before_release"); err != nil {
			return err
		}
		if env.DesiredState == lifecycle.DesiredDeleted {
			if err := l.Mounts.ReleaseEnvironment(ctx, env.ID); err != nil {
				return err
			}
		}
	}
	if err := l.absent(ctx, env, runtime); err != nil {
		return err
	}
	if err := l.retireAttachment(ctx, env, runtime); err != nil {
		return err
	}
	return l.applyEnv(ctx, env.ID, lifecycle.EnvRuntimeRemoved)
}

func (l *Loop) retireAttachment(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.Attachments == nil {
		return nil
	}
	return l.Attachments.RetireRuntime(ctx, env.ID, runtime.ID, runtime.Generation)
}

// resolveCreatingStop finishes a create that a stop or delete interrupted.
// A missing observation is not absence: FindByLabels already ran, and a failed
// lookup marked the environment UNKNOWN before this call.
func (l *Loop) resolveCreatingStop(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, hasRuntime bool, found []Container) error {
	workloads, sidecars := splitRoles(found)
	if len(workloads) > 1 || len(sidecars) > 1 {
		return l.markUnknown(ctx, env)
	}
	if len(workloads) == 1 {
		if (runtime.ContainerID == nil || *runtime.ContainerID == "") && hasRuntime {
			if err := l.rememberWorkload(ctx, &runtime, workloads[0].ID); err != nil {
				return err
			}
		}
		if (runtime.SidecarContainerID == nil || *runtime.SidecarContainerID == "") && len(sidecars) == 1 {
			if err := l.rememberSidecar(ctx, &runtime, sidecars[0].ID); err != nil {
				return err
			}
		}
		return l.confirmCreated(ctx, env.ID)
	}
	if len(sidecars) == 1 {
		return l.markUnknown(ctx, env)
	}
	if err := l.releaseAbsentCharge(ctx, env, runtime, hasRuntime); err != nil {
		return err
	}
	return l.applyEnv(ctx, env.ID, lifecycle.EnvCreationAbsent)
}

func (l *Loop) releaseAbsentCharge(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, hasRuntime bool) error {
	if l.Capacity == nil || !hasRuntime {
		return nil
	}
	for range 6 {
		row, err := l.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
			EnvironmentID: env.ID, RuntimeGeneration: runtime.Generation,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var event lifecycle.AllocEvent
		switch lifecycle.AllocState(row.State) {
		case lifecycle.AllocReleased:
			return nil
		case lifecycle.AllocReserved:
			event = lifecycle.AllocExecute
		case lifecycle.AllocProvisioning, lifecycle.AllocActive:
			event = lifecycle.AllocAmbiguous
		case lifecycle.AllocReconciling, lifecycle.AllocBlocked:
			event = lifecycle.AllocAbsent
		case lifecycle.AllocReleasing:
			event = lifecycle.AllocReleasedEv
		default:
			return fmt.Errorf("allocation %s cannot be released after an unfinished create", row.State)
		}
		if err := l.Capacity.Advance(ctx, env.ID, runtime.Generation, event); err != nil {
			return err
		}
	}
	return fmt.Errorf("allocation for %s did not release", env.ID)
}

func (l *Loop) inspect(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, hasRuntime bool) error {
	if !hasRuntime || runtime.ContainerID == nil {
		return l.markUnknown(ctx, env)
	}
	seen, err := l.Runtime.Inspect(ctx, *runtime.ContainerID)
	if err != nil {
		return l.markUnknown(ctx, env)
	}
	next := lifecycle.EnvStopped
	if seen.Running {
		next = lifecycle.EnvRunning
	}
	return l.forceObserved(ctx, env.ID, lifecycle.EnvState(env.ObservedState), next)
}

func (l *Loop) hello(ctx, callCtx context.Context, runtime sqlcgen.RuntimeInstance, launcher Launcher) error {
	session, err := l.DB.Queries().GetSession(ctx, runtime.ID)
	epoch := int64(1)
	if err == nil {
		epoch = session.Epoch + 1
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	instanceID, err := launcher.Hello(callCtx, uint64(epoch))
	if err != nil {
		return err
	}
	if err := l.storeEpoch(ctx, runtime.ID, epoch); err != nil {
		return err
	}
	if runtime.LauncherInstanceID == nil || *runtime.LauncherInstanceID == "" {
		return l.DB.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
			ContainerID: runtime.ContainerID, LauncherInstanceID: &instanceID, ID: runtime.ID,
		})
	}
	return nil
}

func (l *Loop) storeEpoch(ctx context.Context, runtimeID string, epoch int64) error {
	now := l.Now().UTC().Format(time.RFC3339Nano)
	_, err := l.DB.Queries().GetSession(ctx, runtimeID)
	if errors.Is(err, sql.ErrNoRows) {
		return l.DB.Queries().InsertSession(ctx, sqlcgen.InsertSessionParams{
			RuntimeInstanceID: runtimeID, Epoch: epoch, UpdatedAt: now,
		})
	}
	if err != nil {
		return err
	}
	_, err = l.DB.Queries().UpdateSessionEpoch(ctx, sqlcgen.UpdateSessionEpochParams{
		Epoch: epoch, UpdatedAt: now, RuntimeInstanceID: runtimeID,
	})
	return err
}

func (l *Loop) applyLauncher(ctx context.Context, job sqlcgen.Job, reason string, view AttemptView) error {
	kind, ok := lifecycle.ClassifyLauncherObservation(lifecycle.LauncherObservation{
		Phase: view.Phase, GroupEmpty: view.GroupEmpty, EscapedPIDs: view.EscapedPIDs,
		ExitCode: view.ExitCode, TermSignal: view.TermSignal,
	}, lifecycle.JobState(job.Status), reason)
	if !ok {
		return nil
	}
	var code *int64
	if view.ExitCode != nil {
		v := int64(*view.ExitCode)
		code = &v
	}
	if terminalObservation(kind) {
		if err := hit("after_completion_observe"); err != nil {
			return err
		}
	}
	return l.applyJob(ctx, job, kind, code)
}

func terminalObservation(kind lifecycle.JobEventKind) bool {
	switch kind {
	case lifecycle.JobNaturalSuccess, lifecycle.JobNaturalFailure, lifecycle.JobLaunchFailed,
		lifecycle.JobCancelTermination, lifecycle.JobTimeoutTermination:
		return true
	default:
		return false
	}
}

func (l *Loop) noteDeadline(ctx context.Context, job sqlcgen.Job, attemptID string, term sqlcgen.Termination, haveTerm bool) error {
	if !haveTerm {
		return nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, term.VerifyDeadline)
	if err != nil {
		return nil
	}
	if l.Now().Before(deadline) {
		return nil
	}
	fresh, err := l.DB.Queries().GetJob(ctx, job.ID)
	if err != nil {
		return err
	}
	if lifecycle.ApplyJob(lifecycle.JobState(fresh.Status), lifecycle.JobInput{}).Class == lifecycle.TerminalPreserved {
		return nil
	}
	recorded, err := l.findingRecorded(ctx, attemptID, verificationDeadlineFinding)
	if err != nil {
		return err
	}
	if !recorded {
		if err := RecordFinding(ctx, dbTx(l.DB), sqlcgen.InsertRecoveryFindingParams{
			ID: l.NewID(), JobID: job.ID, AttemptID: attemptID, Source: SourceRuntimeInspection,
			Finding: verificationDeadlineFinding, Exhausted: 0,
			CreatedAt: l.Now().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			return err
		}
	}
	if l.wait == nil {
		l.wait = map[string]time.Time{}
	}
	// A repeat at this same clock reading waits. The next distinct time retries.
	// TerminationVerifyMs already defined the deadline; it is not a second silence.
	l.wait[job.ID] = l.Now().Add(time.Nanosecond)
	return nil
}

func (l *Loop) findingRecorded(ctx context.Context, attemptID, text string) (bool, error) {
	rows, err := l.DB.Queries().ListRecoveryFindingsByAttempt(ctx, attemptID)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Source == SourceRuntimeInspection && row.Finding == text {
			return true, nil
		}
	}
	return false, nil
}

func (l *Loop) applyJob(ctx context.Context, job sqlcgen.Job, kind lifecycle.JobEventKind, exitCode *int64) error {
	fresh, err := l.DB.Queries().GetJob(ctx, job.ID)
	if err != nil {
		return err
	}
	decision := lifecycle.ApplyJob(lifecycle.JobState(fresh.Status), lifecycle.JobInput{Kind: kind})
	if decision.Class != lifecycle.Valid && decision.Class != lifecycle.Recorded {
		return nil
	}
	if decision.Next == fresh.Status {
		return nil
	}
	now := l.Now().UTC().Format(time.RFC3339Nano)
	params := sqlcgen.UpdateJobStatusParams{
		Status: decision.Next, TerminationReason: fresh.TerminationReason, ExitCode: fresh.ExitCode,
		StartedAt: fresh.StartedAt, FinishedAt: fresh.FinishedAt, ID: fresh.ID, Revision: fresh.Revision,
	}
	if exitCode != nil {
		params.ExitCode = exitCode
	}
	if terminalJobStatus(decision.Next) {
		params.FinishedAt = &now
	}
	rows, err := l.DB.Queries().UpdateJobStatus(ctx, params)
	if err != nil {
		return err
	}
	if rows != 1 {
		return ErrStale
	}
	return nil
}

func terminalJobStatus(status string) bool {
	switch lifecycle.JobState(status) {
	case lifecycle.JobSucceeded, lifecycle.JobFailed, lifecycle.JobCanceled, lifecycle.JobTimedOut, lifecycle.JobLost:
		return true
	default:
		return false
	}
}

func decodeLaunch(blob []byte) (apiv1.LaunchSpec, bool) {
	if len(blob) == 0 {
		return apiv1.LaunchSpec{}, false
	}
	var spec apiv1.LaunchSpec
	if err := proto.Unmarshal(blob, &spec); err != nil || len(spec.GetArgv()) == 0 {
		return apiv1.LaunchSpec{}, false
	}
	return spec, true
}

func (l *Loop) requireOpen(ctx context.Context) error {
	return l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		return store.RequireOpen(ctx, q)
	})
}

func (l *Loop) applyEnv(ctx context.Context, environmentID string, kind lifecycle.EnvEventKind) error {
	return l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		env, err := q.GetEnvironment(ctx, environmentID)
		if err != nil {
			return err
		}
		decision := lifecycle.ApplyEnv(lifecycle.EnvState(env.ObservedState), lifecycle.EnvInput{Kind: kind})
		if decision.Class != lifecycle.Valid || decision.Next == env.ObservedState {
			return nil
		}
		_, err = q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
			ObservedState: decision.Next, ID: environmentID,
		})
		return err
	})
}

func (l *Loop) forceObserved(ctx context.Context, environmentID string, from, to lifecycle.EnvState) error {
	decision := lifecycle.ApplyEnv(from, lifecycle.EnvInput{Kind: lifecycle.EnvInspection, Inspected: to, IdentityMatch: true})
	if decision.Class != lifecycle.Valid {
		return nil
	}
	_, err := l.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: decision.Next, ID: environmentID,
	})
	return err
}

func (l *Loop) markUnknown(ctx context.Context, env sqlcgen.Environment) error {
	decision := lifecycle.ApplyEnv(lifecycle.EnvState(env.ObservedState), lifecycle.EnvInput{Kind: lifecycle.EnvInspectionUnavailable})
	_, err := l.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{
		ObservedState: decision.Next, ID: env.ID,
	})
	return err
}

func (l *Loop) ensureAttempt(ctx context.Context, job sqlcgen.Job, generation int64) (sqlcgen.Attempt, error) {
	existing, err := l.DB.Queries().GetAttemptByJob(ctx, job.ID)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return sqlcgen.Attempt{}, err
	}
	decision := lifecycle.ApplyJob(lifecycle.JobState(job.Status), lifecycle.JobInput{Kind: lifecycle.JobLaunchAuthorized})
	if decision.Class != lifecycle.Valid {
		return sqlcgen.Attempt{}, ErrAttemptMissing
	}
	now := l.Now().UTC().Format(time.RFC3339Nano)
	attempt := sqlcgen.Attempt{
		ID: l.NewID(), JobID: job.ID, EnvironmentID: job.EnvironmentID, ProjectID: job.ProjectID, CreatedAt: now,
	}
	err = l.DB.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		rows, err := q.UpdateJobStatus(ctx, sqlcgen.UpdateJobStatusParams{
			Status: decision.Next, TerminationReason: job.TerminationReason, ExitCode: job.ExitCode,
			StartedAt: &now, FinishedAt: job.FinishedAt, ID: job.ID, Revision: job.Revision,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return ErrStale
		}
		return q.InsertAttempt(ctx, sqlcgen.InsertAttemptParams{
			ID: attempt.ID, JobID: job.ID, EnvironmentID: job.EnvironmentID, ProjectID: job.ProjectID,
			RuntimeGeneration: &generation, CreatedAt: now,
		})
	})
	return attempt, err
}

func (l *Loop) allocate(ctx context.Context, env sqlcgen.Environment) (sqlcgen.RuntimeInstance, error) {
	raw, err := l.DB.Queries().MaxRuntimeGeneration(ctx, env.ID)
	if err != nil {
		return sqlcgen.RuntimeInstance{}, err
	}
	generation := asInt(raw) + 1
	id := l.NewID()
	if err := l.DB.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: id, EnvironmentID: env.ID, ProjectID: env.ProjectID, Generation: generation,
		CreatedAt: l.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		return sqlcgen.RuntimeInstance{}, err
	}
	return l.DB.Queries().GetRuntimeInstance(ctx, id)
}

func (l *Loop) ensureConfig(ctx context.Context, runtimeID, ref, imageID string, cpu, memory, pids int64) error {
	_, err := l.DB.Queries().GetRuntimeConfig(ctx, runtimeID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return l.DB.Queries().InsertRuntimeConfig(ctx, sqlcgen.InsertRuntimeConfigParams{
		RuntimeInstanceID: runtimeID, ImageRef: ref, ResolvedImageID: imageID,
		CpuMillis: cpu, MemoryBytes: memory, Pids: pids,
	})
}

func (l *Loop) finishRecreate(ctx context.Context, environmentID string) error {
	ops, err := l.DB.Queries().ListOperationsByState(ctx, string(lifecycle.OpExecuting))
	if err != nil {
		return err
	}
	for _, op := range ops {
		if op.OperationType == opRecreate && op.TargetID == environmentID {
			_, err := Observe(ctx, dbTx(l.DB), op, lifecycle.OpVerified, 0, l.Now().UTC().Format(time.RFC3339Nano), "succeeded")
			return err
		}
	}
	return nil
}

func (l *Loop) latest(ctx context.Context, environmentID string) (sqlcgen.RuntimeInstance, bool, error) {
	row, err := l.DB.Queries().GetLatestRuntime(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlcgen.RuntimeInstance{}, false, nil
	}
	if err != nil {
		return sqlcgen.RuntimeInstance{}, false, err
	}
	return row, true, nil
}

func (l *Loop) activeJob(ctx context.Context, environmentID string) (sqlcgen.Job, bool, error) {
	job, err := l.DB.Queries().GetActiveJob(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return sqlcgen.Job{}, false, nil
	}
	if err != nil {
		return sqlcgen.Job{}, false, err
	}
	return job, true, nil
}

func (l *Loop) recreateOpen(ctx context.Context, environmentID string) (bool, error) {
	ops, err := l.DB.Queries().ListOperationsByState(ctx, string(lifecycle.OpExecuting))
	if err != nil {
		return false, err
	}
	for _, op := range ops {
		if op.OperationType == opRecreate && op.TargetID == environmentID {
			return true, nil
		}
	}
	return false, nil
}

func identityLabels(env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) map[string]string {
	return map[string]string{
		labelEnvironment: env.ID,
		labelProject:     env.ProjectID,
		labelGeneration:  strconv.FormatInt(runtime.Generation, 10),
		labelRuntime:     runtime.ID,
	}
}

func asInt(raw any) int64 {
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	default:
		return 0
	}
}

func newID() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

func dbTx(db *store.DB) Tx {
	return func(ctx context.Context, fn func(Queries) error) error {
		return db.WithTx(ctx, func(q *sqlcgen.Queries) error { return fn(q) })
	}
}
