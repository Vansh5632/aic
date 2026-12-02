package broker

import (
	"context"
	"fmt"
	"strconv"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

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
		CapDrop:       []string{"NET_ADMIN", "NET_RAW", "SYS_ADMIN"},
		SecurityOpt:   []string{"no-new-privileges:true"},
		Privileged:    false,
		NetworkMode:   "none",
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		Resources: container.Resources{
			NanoCPUs:  spec.CPUMillis * 1_000_000,
			Memory:    spec.MemoryBytes,
			PidsLimit: &pids,
		},
	}
}

// Create creates one runtime container and does not start it.
func (c *Client) Create(ctx context.Context, spec RuntimeSpec) (string, error) {
	if spec.CPUMillis <= 0 || spec.MemoryBytes <= 0 || spec.Pids <= 0 {
		return "", fmt.Errorf("cpu, memory, and pid limits are required")
	}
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
		HostConfig: runtimeHostConfig(spec),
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
	return err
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

func runtimeLabels(spec RuntimeSpec) map[string]string {
	return map[string]string{
		LabelEnvironment: spec.EnvironmentID,
		LabelProject:     spec.ProjectID,
		LabelGeneration:  strconv.FormatInt(spec.Generation, 10),
		LabelRuntime:     spec.RuntimeID,
		LabelRole:        RoleWorkload,
	}
}
