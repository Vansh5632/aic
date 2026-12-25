package broker

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// ErrNotFound is returned when Docker has no container with the given id.
var ErrNotFound = errors.New("container not found")

func requireCgroupParent(parent string) error {
	if parent == "" || !strings.HasSuffix(parent, ".slice") || strings.Contains(parent, "/") {
		return fmt.Errorf("cgroup parent must be a systemd slice name")
	}
	return nil
}

// MountSpec is one host bind published into the runtime.
type MountSpec struct {
	Source   string
	Target   string
	ReadOnly bool
}

const (
	LabelEnvironment = "aic.environment_id"
	LabelProject     = "aic.project_id"
	LabelGeneration  = "aic.generation"
	LabelRuntime     = "aic.runtime_id"
	LabelRole        = "aic.role"
	RoleWorkload     = "workload"
	RoleSidecar      = "sidecar"

	// ControlNetworkName is the Docker network the sidecar uses to dial aicd.
	ControlNetworkName = "aic-control"
	LabelNetwork       = "aic.network"
	NetworkControl     = "control"
)

// RuntimeSpec is one offline runtime generation. The caller supplies the image
// reference and the limits. This package does not pull an image.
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
	// Network is the Docker network name. Empty and "none" stay disconnected.
	Network string
}

// Found is one container matched by identity labels.
type Found struct {
	ID      string
	Running bool
	Status  string
	Labels  map[string]string
}

// ImageID inspects a local image. It does not pull.
func (c *Client) ImageID(ctx context.Context, ref string) (string, error) {
	res, err := c.cli.ImageInspect(ctx, ref)
	if err != nil {
		return "", err
	}
	if res.ID == "" {
		return "", fmt.Errorf("image %q has no id", ref)
	}
	return res.ID, nil
}

// runtimeHostConfig is the workload container boundary from FR-88.
// The launcher binary is the only bind. Host networking, privileged mode,
// and the three network-admin capabilities are not granted.
func runtimeHostConfig(spec RuntimeSpec) *container.HostConfig {
	pids := spec.Pids
	return &container.HostConfig{
		Binds:         []string{spec.LauncherPath + ":/aic-launcher:ro"},
		Mounts:        runtimeMounts(spec.Mounts),
		CapDrop:       []string{"NET_ADMIN", "NET_RAW", "SYS_ADMIN"},
		SecurityOpt:   []string{"no-new-privileges:true"},
		Privileged:    false,
		NetworkMode:   "none",
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		Resources: container.Resources{
			NanoCPUs:     spec.CPUMillis * 1_000_000,
			Memory:       spec.MemoryBytes,
			MemorySwap:   spec.MemoryBytes,
			PidsLimit:    &pids,
			CgroupParent: spec.CgroupParent,
		},
	}
}

func workloadNetwork(name string) (container.NetworkMode, error) {
	switch name {
	case "", "none":
		return "none", nil
	case "host", "bridge", ControlNetworkName:
		return "", fmt.Errorf("unsupported network mode %q", name)
	default:
		return container.NetworkMode(name), nil
	}
}

// Create creates one runtime container and does not start it.
func (c *Client) Create(ctx context.Context, spec RuntimeSpec) (string, error) {
	if spec.CPUMillis <= 0 || spec.MemoryBytes <= 0 || spec.Pids <= 0 {
		return "", fmt.Errorf("cpu, memory, and pid limits are required")
	}
	if err := requireCgroupParent(spec.CgroupParent); err != nil {
		return "", err
	}
	mode, err := workloadNetwork(spec.Network)
	if err != nil {
		return "", err
	}
	host := runtimeHostConfig(spec)
	host.NetworkMode = mode
	created, err := c.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: spec.Name,
		Config: &container.Config{
			Image:        spec.Image,
			Entrypoint:   []string{"/aic-launcher"},
			OpenStdin:    true,
			StdinOnce:    false,
			Tty:          false,
			AttachStdin:  true,
			AttachStdout: true,
			AttachStderr: true,
			Labels:       runtimeLabels(spec),
		},
		HostConfig: host,
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

// Start starts a container that already exists.
func (c *Client) Start(ctx context.Context, containerID string) error {
	_, err := c.cli.ContainerStart(ctx, containerID, client.ContainerStartOptions{})
	return err
}

// Stop asks the container to stop. timeoutSeconds is the runtime grace.
// Zero means the engine sends SIGKILL immediately.
func (c *Client) Stop(ctx context.Context, containerID string, timeoutSeconds int) error {
	timeout := timeoutSeconds
	_, err := c.cli.ContainerStop(ctx, containerID, client.ContainerStopOptions{Timeout: &timeout})
	if cerrdefs.IsNotFound(err) {
		return ErrNotFound
	}
	return err
}

// FindByLabelKey lists containers, including stopped ones, that carry the label key.
func (c *Client) FindByLabelKey(ctx context.Context, key string) ([]Found, error) {
	filters := make(client.Filters)
	filters.Add("label", key)
	res, err := c.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		return nil, err
	}
	found := make([]Found, 0, len(res.Items))
	for _, item := range res.Items {
		found = append(found, Found{
			ID:      item.ID,
			Running: item.State == container.StateRunning,
			Status:  item.Status,
			Labels:  item.Labels,
		})
	}
	return found, nil
}

// FindByLabels lists containers, including stopped ones, that carry every label.
func (c *Client) FindByLabels(ctx context.Context, labels map[string]string) ([]Found, error) {
	filters := make(client.Filters)
	for key, value := range labels {
		filters.Add("label", key+"="+value)
	}
	res, err := c.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		return nil, err
	}
	found := make([]Found, 0, len(res.Items))
	for _, item := range res.Items {
		found = append(found, Found{
			ID:      item.ID,
			Running: item.State == container.StateRunning,
			Status:  item.Status,
			Labels:  item.Labels,
		})
	}
	return found, nil
}

func runtimeMounts(specs []MountSpec) []mount.Mount {
	if len(specs) == 0 {
		return nil
	}
	out := make([]mount.Mount, 0, len(specs))
	for _, spec := range specs {
		opts := &mount.BindOptions{Propagation: mount.PropagationRPrivate, CreateMountpoint: false}
		item := mount.Mount{Type: mount.TypeBind, Source: spec.Source, Target: spec.Target, BindOptions: opts}
		if spec.ReadOnly {
			item.ReadOnly = true
			opts.ReadOnlyForceRecursive = true
		}
		out = append(out, item)
	}
	return out
}

// MountView is one mount read back from a container.
type MountView struct {
	Source      string
	Destination string
	Propagation string
	RW          bool
}

// MountInspection is the mount set and generation label of one container.
type MountInspection struct {
	Generation string
	Mounts     []MountView
}

// InspectMounts reads the container's mounts before it is started.
func (c *Client) InspectMounts(ctx context.Context, containerID string) (MountInspection, error) {
	res, err := c.cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return MountInspection{}, ErrNotFound
		}
		return MountInspection{}, err
	}
	out := MountInspection{}
	if res.Container.Config != nil {
		out.Generation = res.Container.Config.Labels[LabelGeneration]
	}
	for _, item := range res.Container.Mounts {
		out.Mounts = append(out.Mounts, MountView{
			Source: item.Source, Destination: item.Destination, Propagation: string(item.Propagation), RW: item.RW,
		})
	}
	return out, nil
}

func runtimeLabels(spec RuntimeSpec) map[string]string {
	return map[string]string{
		LabelEnvironment: spec.EnvironmentID,
		LabelProject:     spec.ProjectID,
		LabelGeneration:  strconv.FormatInt(spec.Generation, 10),
		LabelRuntime:     spec.RuntimeID,
		LabelRole:        RoleWorkload,
	}
}
