package broker

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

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

// EnsureControlNetwork returns the labeled control network and its gateway.
// Docker chooses the subnet. A network without the control label is not adopted.
func (c *Client) EnsureControlNetwork(ctx context.Context) (string, net.IP, error) {
	filters := make(client.Filters)
	filters.Add("label", LabelNetwork+"="+NetworkControl)
	listed, err := c.cli.NetworkList(ctx, client.NetworkListOptions{Filters: filters})
	if err != nil {
		return "", nil, err
	}
	var id string
	switch len(listed.Items) {
	case 0:
		ipv4, ipv6 := true, false
		created, err := c.cli.NetworkCreate(ctx, ControlNetworkName, client.NetworkCreateOptions{
			Driver:     "bridge",
			EnableIPv4: &ipv4,
			EnableIPv6: &ipv6,
			Labels:     map[string]string{LabelNetwork: NetworkControl},
		})
		if err != nil {
			return "", nil, err
		}
		id = created.ID
	case 1:
		id = listed.Items[0].ID
	default:
		return "", nil, fmt.Errorf("more than one control network")
	}
	inspected, err := c.cli.NetworkInspect(ctx, id, client.NetworkInspectOptions{})
	if err != nil {
		return "", nil, err
	}
	gateway, ok := gatewayIP(inspected.Network.IPAM)
	if !ok {
		return "", nil, fmt.Errorf("control network %s has no gateway", inspected.Network.Name)
	}
	return inspected.Network.Name, gateway, nil
}

// CreateSidecar creates the sidecar container and does not start it.
// The container joins the control network. It does not receive the Docker socket.
func (c *Client) CreateSidecar(ctx context.Context, spec SidecarSpec) (string, error) {
	if spec.CPUMillis <= 0 || spec.MemoryBytes <= 0 || spec.Pids <= 0 || spec.Image == "" || spec.Network == "" || spec.Endpoint == "" || spec.Redial == "" || spec.CertDir == "" || spec.BinaryPath == "" {
		return "", fmt.Errorf("sidecar image, network, endpoint, certificate, and limits are required")
	}
	if err := requireCgroupParent(spec.CgroupParent); err != nil {
		return "", err
	}
	user, err := sidecarUser(spec.CertDir)
	if err != nil {
		return "", err
	}
	remap, err := c.daemonRemapsUsers(ctx)
	if err != nil {
		return "", err
	}
	created, err := c.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: spec.Name,
		Config: &container.Config{
			Image:      spec.Image,
			User:       user,
			Entrypoint: []string{"/aic-sidecar"},
			Cmd: []string{
				"--endpoint", spec.Endpoint,
				"--certs", "/run/aic-sidecar",
				"--environment-id", spec.EnvironmentID,
				"--runtime-id", spec.RuntimeID,
				"--generation", strconv.FormatInt(spec.Generation, 10),
				"--redial", spec.Redial,
			},
			Labels: sidecarLabels(spec),
		},
		HostConfig: sidecarHostConfig(spec, remap),
	})
	if err != nil {
		return "", err
	}
	return created.ID, nil
}

func sidecarHostConfig(spec SidecarSpec, hostUserNS bool) *container.HostConfig {
	pids := spec.Pids
	cfg := &container.HostConfig{
		Binds: []string{
			spec.BinaryPath + ":/aic-sidecar:ro",
			spec.CertDir + ":/run/aic-sidecar:ro",
		},
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges:true"},
		ReadonlyRootfs: true,
		Privileged:     false,
		NetworkMode:    container.NetworkMode(spec.Network),
		RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyDisabled},
		Resources: container.Resources{
			NanoCPUs:     spec.CPUMillis * 1_000_000,
			Memory:       spec.MemoryBytes,
			PidsLimit:    &pids,
			CgroupParent: spec.CgroupParent,
		},
	}
	// A remapped sidecar uid is not the host uid that owns the mode 0600 key.
	// The host user namespace keeps the process uid equal to that owner.
	// The workload container stays in the daemon's user namespace.
	if hostUserNS {
		cfg.UsernsMode = "host"
	}
	return cfg
}

// CgroupDriver reports the daemon's cgroup driver and version.
func (c *Client) CgroupDriver(ctx context.Context) (string, string, error) {
	info, err := c.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return "", "", err
	}
	return info.Info.CgroupDriver, info.Info.CgroupVersion, nil
}

func (c *Client) daemonRemapsUsers(ctx context.Context) (bool, error) {
	info, err := c.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return false, err
	}
	for _, opt := range info.Info.SecurityOptions {
		if strings.Contains(opt, "userns") {
			return true, nil
		}
	}
	return false, nil
}

// sidecarUser is the certificate directory owner. The sidecar drops every
// capability, so it can read a mode 0600 key only when it runs as that owner.
func sidecarUser(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("certificate directory owner is unavailable")
	}
	return fmt.Sprintf("%d:%d", stat.Uid, stat.Gid), nil
}

func sidecarLabels(spec SidecarSpec) map[string]string {
	return map[string]string{
		LabelEnvironment: spec.EnvironmentID,
		LabelProject:     spec.ProjectID,
		LabelGeneration:  strconv.FormatInt(spec.Generation, 10),
		LabelRuntime:     spec.RuntimeID,
		LabelRole:        RoleSidecar,
	}
}

func gatewayIP(ipam network.IPAM) (net.IP, bool) {
	for _, cfg := range ipam.Config {
		if cfg.Gateway.IsValid() {
			if ip := net.ParseIP(cfg.Gateway.String()); ip != nil {
				return ip, true
			}
		}
		if !cfg.Subnet.IsValid() {
			continue
		}
		next := cfg.Subnet.Addr().Next()
		if cfg.Subnet.Contains(next) {
			if ip := net.ParseIP(next.String()); ip != nil {
				return ip, true
			}
		}
	}
	return nil, false
}
