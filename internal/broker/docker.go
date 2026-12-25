// Package broker is the M1 slice of Docker authority: create a launcher
// container, attach to it, inspect it, and remove it.
package broker

import (
	"context"
	"io"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// DockerAPIVersion is the Engine API this spike speaks. It is the maximum
// version of github.com/moby/moby/client v0.6.3 and the version named by the
// ADR-0006 attach reference. The lab engine is Docker 29.9.3.
const DockerAPIVersion = "1.57"

// SpikeLabel marks containers created by the M1 driver.
const SpikeLabel = "aic.spike"

// Client talks to the local Docker daemon.
type Client struct {
	cli *client.Client
}

// New opens a Docker client. The client speaks at most DockerAPIVersion and
// negotiates downward to the daemon it connects to.
func New() (*Client, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &Client{cli: cli}, nil
}

// Close releases the client.
func (c *Client) Close() error {
	return c.cli.Close()
}

// LauncherSpec is a container whose entrypoint is the mounted launcher.
type LauncherSpec struct {
	Name         string
	Image        string
	LauncherPath string
	CapDrop      []string
	// Failpoint is copied into the container environment as AIC_FAILPOINT.
	// The default launcher binary ignores it. The failpoints build reads it.
	Failpoint string
}

// CreateLauncherContainer creates and starts a launcher container.
func (c *Client) CreateLauncherContainer(ctx context.Context, spec LauncherSpec) (string, error) {
	env := []string{}
	if spec.Failpoint != "" {
		env = append(env, "AIC_FAILPOINT="+spec.Failpoint)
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
			Env:          env,
			Labels:       map[string]string{SpikeLabel: "m1"},
		},
		HostConfig: &container.HostConfig{
			Binds:         []string{spec.LauncherPath + ":/aic-launcher:ro"},
			CapDrop:       spec.CapDrop,
			NetworkMode:   "none",
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyDisabled},
		},
	})
	if err != nil {
		return "", err
	}
	if _, err := c.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return created.ID, err
	}
	return created.ID, nil
}

// Attach is one Docker Attach session with stdout and stderr already split.
type Attach struct {
	Stdin  io.WriteCloser
	Stdout io.Reader
	Stderr io.Reader
	close  func()
}

// Close detaches. With StdinOnce false the container keeps running.
func (a *Attach) Close() {
	if a != nil && a.close != nil {
		a.close()
	}
}

// Attach opens the launcher's stdio. logs=0, so only new output is read.
func (c *Client) Attach(ctx context.Context, containerID string) (*Attach, error) {
	res, err := c.cli.ContainerAttach(ctx, containerID, client.ContainerAttachOptions{
		Stream: true,
		Stdin:  true,
		Stdout: true,
		Stderr: true,
		Logs:   false,
	})
	if err != nil {
		return nil, err
	}
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	go func() {
		_, copyErr := stdcopy.StdCopy(outW, errW, res.Reader)
		outW.CloseWithError(copyErr)
		errW.CloseWithError(copyErr)
	}()
	return &Attach{
		Stdin:  res.Conn,
		Stdout: outR,
		Stderr: errR,
		close:  res.Close,
	}, nil
}

// State is the inspected runtime, not a job observation.
type State struct {
	Running   bool
	Status    string
	Pid       int
	ExitCode  int
	StartedAt string
	OOMKilled bool
}

// Inspect reads the container from Docker.
func (c *Client) Inspect(ctx context.Context, containerID string) (State, error) {
	res, err := c.cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return State{}, ErrNotFound
		}
		return State{}, err
	}
	st := res.Container.State
	if st == nil {
		return State{}, nil
	}
	return State{Running: st.Running, Status: string(st.Status), Pid: st.Pid, ExitCode: st.ExitCode, StartedAt: st.StartedAt, OOMKilled: st.OOMKilled}, nil
}

// Remove force-removes the container. It returns ErrNotFound when Docker has none.
func (c *Client) Remove(ctx context.Context, containerID string) error {
	_, err := c.cli.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{Force: true})
	if cerrdefs.IsNotFound(err) {
		return ErrNotFound
	}
	return err
}
