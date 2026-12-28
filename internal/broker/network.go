package broker

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	LabelNetworkResource = "aic.network_resource"
	LabelOperation       = "aic.operation_id"
)

// ErrUnknown is returned when a network inspection cannot see the outcome.
var ErrUnknown = fmt.Errorf("network outcome unknown")

// ErrNetworkConflict is returned when a network create collides.
var ErrNetworkConflict = fmt.Errorf("network conflict")

// ErrRefuseRepeat is returned when an ambiguous create or delete must not be repeated.
var ErrRefuseRepeat = fmt.Errorf("refuse to repeat ambiguous network change")

// NetworkSpec is one bridge the platform asks Docker to create.
type NetworkSpec struct {
	Name        string
	ProjectID   string
	ResourceID  string
	Generation  string
	OperationID string
	Subnet      string
	Bridge      string
	Internal    bool
	Timeout     time.Duration
}

// NetworkView is one inspected bridge.
type NetworkView struct {
	ID         string
	Name       string
	Subnet     string
	ProjectID  string
	ResourceID string
	Generation string
	Present    bool
}

// NetworkIPAM is one Docker network IPv4 subnet observed at inspection time.
type NetworkIPAM struct {
	ID     string
	Name   string
	Subnet string
}

// EndpointView is one container attachment on a bridge.
type EndpointView struct {
	IP      string
	MAC     string
	Veth    string
	IfIndex int
}

// WatchHints reports that Docker emitted an event. The event is a hint.
// The caller decides when to inspect.
func (c *Client) WatchHints(ctx context.Context, hint func()) error {
	if c == nil || c.cli == nil || hint == nil {
		return nil
	}
	stream := c.cli.Events(ctx, client.EventsListOptions{})
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-stream.Messages:
			if !ok {
				return nil
			}
			hint()
		case <-stream.Err:
			return nil
		}
	}
}

// CreateNetwork creates a labeled bridge. IPv6 is off. The caller supplies
// the subnet, the bridge name, and the removal bound; this function does
// not invent them.
func (c *Client) CreateNetwork(ctx context.Context, spec NetworkSpec) (string, error) {
	if spec.Name == "" || spec.ProjectID == "" || spec.ResourceID == "" || spec.OperationID == "" || spec.Subnet == "" || spec.Bridge == "" {
		return "", fmt.Errorf("network name, project, resource, operation, subnet, and bridge are required")
	}
	prefix, err := netip.ParsePrefix(spec.Subnet)
	if err != nil {
		return "", err
	}
	prefix = prefix.Masked()
	if !prefix.Addr().Is4() || prefix.Bits() > 30 {
		return "", fmt.Errorf("subnet %s is not an IPv4 prefix with a gateway address", spec.Subnet)
	}
	ipv6 := false
	created, err := c.cli.NetworkCreate(ctx, spec.Name, client.NetworkCreateOptions{
		Driver:     "bridge",
		EnableIPv6: &ipv6,
		Internal:   spec.Internal,
		IPAM: &network.IPAM{Config: []network.IPAMConfig{{
			Subnet:  prefix,
			Gateway: prefix.Addr().Next(),
		}}},
		Options: map[string]string{"com.docker.network.bridge.name": spec.Bridge},
		Labels: map[string]string{
			LabelProject:         spec.ProjectID,
			LabelNetworkResource: spec.ResourceID,
			LabelGeneration:      spec.Generation,
			LabelOperation:       spec.OperationID,
		},
	})
	if err != nil {
		if cerrdefs.IsConflict(err) {
			return "", ErrNetworkConflict
		}
		return "", err
	}
	return created.ID, nil
}

// ListNetworkIPAM inspects every Docker network and returns its IPv4
// subnets. A list or inspect failure is ErrUnknown. Networks without an
// IPv4 subnet are omitted.
func (c *Client) ListNetworkIPAM(ctx context.Context) ([]NetworkIPAM, error) {
	listed, err := c.cli.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, ErrUnknown
	}
	var out []NetworkIPAM
	for _, item := range listed.Items {
		inspected, err := c.cli.NetworkInspect(ctx, item.ID, client.NetworkInspectOptions{})
		if err != nil {
			return nil, ErrUnknown
		}
		for _, subnet := range ipv4IPAMSubnets(inspected.Network.IPAM.Config) {
			out = append(out, NetworkIPAM{ID: inspected.Network.ID, Name: inspected.Network.Name, Subnet: subnet})
		}
	}
	return out, nil
}

func ipv4IPAMSubnets(configs []network.IPAMConfig) []string {
	var out []string
	for _, cfg := range configs {
		if !cfg.Subnet.IsValid() || !cfg.Subnet.Addr().Is4() {
			continue
		}
		out = append(out, cfg.Subnet.Masked().String())
	}
	return out
}

// InspectNetwork reads one bridge. A missing network is present=false.
// An inspection error other than not-found is ErrUnknown.
func (c *Client) InspectNetwork(ctx context.Context, id string) (NetworkView, error) {
	res, err := c.cli.NetworkInspect(ctx, id, client.NetworkInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return NetworkView{}, nil
		}
		return NetworkView{}, ErrUnknown
	}
	view := NetworkView{
		ID: res.Network.ID, Name: res.Network.Name, Present: true,
		ProjectID: res.Network.Labels[LabelProject], ResourceID: res.Network.Labels[LabelNetworkResource],
		Generation: res.Network.Labels[LabelGeneration],
	}
	if len(res.Network.IPAM.Config) > 0 {
		view.Subnet = res.Network.IPAM.Config[0].Subnet.String()
	}
	return view, nil
}

// RemoveNetwork removes one bridge. The timeout is required.
func (c *Client) RemoveNetwork(ctx context.Context, id string, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("network removal timeout is required")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.cli.NetworkRemove(ctx, id, client.NetworkRemoveOptions{})
	if err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return nil
}

// InspectEndpoint returns the address, MAC, and host veth of one container
// on a bridge. The veth is read from the bridge forwarding table.
func (c *Client) InspectEndpoint(ctx context.Context, networkID, containerID string) (EndpointView, error) {
	res, err := c.cli.NetworkInspect(ctx, networkID, client.NetworkInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return EndpointView{}, ErrNotFound
		}
		return EndpointView{}, ErrUnknown
	}
	ep, ok := res.Network.Containers[containerID]
	if !ok {
		return EndpointView{}, ErrNotFound
	}
	bridge := res.Network.Options["com.docker.network.bridge.name"]
	view := EndpointView{IP: ep.IPv4Address.Addr().String(), MAC: ep.MacAddress.String()}
	veth, err := findVeth("/sys/class/net", bridge, ep.MacAddress.String())
	if err != nil {
		return view, err
	}
	view.Veth = veth
	index, err := readIfIndex("/sys/class/net", veth)
	if err != nil {
		return view, err
	}
	view.IfIndex = index
	return view, nil
}

// EndpointCurrent reports whether a saved endpoint is still this container's
// interface on the bridge. It reads the saved device by name, because an idle
// container drops out of the forwarding table that InspectEndpoint reads.
func (c *Client) EndpointCurrent(ctx context.Context, networkID, containerID string, saved EndpointView) (bool, error) {
	res, err := c.cli.NetworkInspect(ctx, networkID, client.NetworkInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return false, nil
		}
		return false, ErrUnknown
	}
	ep, ok := res.Network.Containers[containerID]
	if !ok || ep.IPv4Address.Addr().String() != saved.IP || !strings.EqualFold(ep.MacAddress.String(), saved.MAC) {
		return false, nil
	}
	return portMatches("/sys/class/net", res.Network.Options["com.docker.network.bridge.name"], saved.Veth, saved.IfIndex)
}

// portMatches reports whether the device has this index and is a port of bridge.
func portMatches(sysRoot, bridge, name string, index int) (bool, error) {
	if bridge == "" || name == "" || filepath.Base(name) != name {
		return false, nil
	}
	got, err := readIfIndex(sysRoot, name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	master, err := os.Readlink(filepath.Join(sysRoot, name, "master"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && got == index && filepath.Base(master) == bridge, err
}

func readIfIndex(sysRoot, name string) (int, error) {
	text, err := os.ReadFile(filepath.Join(sysRoot, name, "ifindex"))
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("ifindex %q", strings.TrimSpace(string(text)))
	}
	return n, nil
}

func findVeth(sysRoot, bridge, mac string) (string, error) {
	if bridge == "" || mac == "" {
		return "", fmt.Errorf("bridge and mac are required")
	}
	raw, err := os.ReadFile(filepath.Join(sysRoot, bridge, "brforward"))
	if err != nil {
		return "", err
	}
	want := strings.ToLower(mac)
	var port int
	found := false
	for len(raw) >= 16 {
		got := fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", raw[0], raw[1], raw[2], raw[3], raw[4], raw[5])
		if got == want {
			port = int(raw[6]) | int(raw[12])<<8
			found = true
			break
		}
		raw = raw[16:]
	}
	if !found {
		return "", fmt.Errorf("mac %s is not in the bridge forwarding table", mac)
	}
	entries, err := os.ReadDir(filepath.Join(sysRoot, bridge, "brif"))
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		text, err := os.ReadFile(filepath.Join(sysRoot, bridge, "brif", entry.Name(), "port_no"))
		if err != nil {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSpace(string(text)), 0, 16)
		if err == nil && int(n) == port {
			return entry.Name(), nil
		}
	}
	return "", fmt.Errorf("bridge port %d has no interface", port)
}

// EncodeFDB builds one brforward record for tests.
func EncodeFDB(mac string, port int) ([]byte, error) {
	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		return nil, fmt.Errorf("mac %s", mac)
	}
	buf := make([]byte, 16)
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 16, 8)
		if err != nil {
			return nil, err
		}
		buf[i] = byte(n)
	}
	buf[6] = byte(port)
	buf[12] = byte(port >> 8)
	return buf, nil
}
