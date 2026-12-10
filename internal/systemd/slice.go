package systemd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	sd "github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"
)

// ErrAmbiguous means the slice call may have landed and the outcome was not observed.
var ErrAmbiguous = errors.New("systemd result is ambiguous")

// ErrFailed means the slice call was observed not to apply the requested properties.
var ErrFailed = errors.New("systemd slice was not applied")

// ErrUnitNotFound means systemd has no unit with that name.
var ErrUnitNotFound = errors.New("systemd unit not found")

// Slice is one parent slice and the properties it must show after the call.
type Slice struct {
	Parent string
	Limits Limits
}

type unitAPI interface {
	StartTransientUnitContext(ctx context.Context, name string, mode string, properties []sd.Property, ch chan<- string) (int, error)
	SetUnitPropertiesContext(ctx context.Context, name string, runtime bool, properties ...sd.Property) error
	GetUnitPropertiesContext(ctx context.Context, unit string) (map[string]interface{}, error)
}

// Client talks to systemd. Tests supply their own unitAPI.
type Client struct {
	api    unitAPI
	closer func()
}

// Dial opens the system bus.
func Dial(ctx context.Context) (*Client, error) {
	raw, err := sd.NewSystemConnectionContext(ctx)
	if err != nil {
		return nil, err
	}
	return &Client{api: translatingConn{raw: raw}, closer: raw.Close}, nil
}

// Close releases the bus connection.
func (c *Client) Close() {
	if c != nil && c.closer != nil {
		c.closer()
	}
}

// EnsureParents creates platform.slice, the control slice, and the workload slice.
func (c *Client) EnsureParents(ctx context.Context, pools Pools) error {
	if err := pools.Validate(); err != nil {
		return err
	}
	platform, err := pools.Platform()
	if err != nil {
		return err
	}
	if err := c.EnsureSlice(ctx, PlatformSlice, Slice{Limits: platform}); err != nil {
		return err
	}
	if err := c.EnsureSlice(ctx, ControlSlice, Slice{Parent: PlatformSlice, Limits: pools.Control}); err != nil {
		return err
	}
	return c.EnsureSlice(ctx, WorkloadSlice, Slice{Parent: PlatformSlice, Limits: pools.Workload})
}

// EnsureSlice creates the slice or sets its properties, then reads them back.
func (c *Client) EnsureSlice(ctx context.Context, name string, spec Slice) error {
	if !strings.HasSuffix(name, ".slice") || strings.Contains(name, "/") {
		return fmt.Errorf("%w: invalid slice name %q", ErrFailed, name)
	}
	if spec.Limits.CPUMillis > ^uint64(0)/1000 {
		return fmt.Errorf("%w: cpu quota overflows", ErrFailed)
	}
	props := sliceProperties(spec)
	existing, err := c.api.GetUnitPropertiesContext(ctx, name)
	switch {
	case err == nil:
		if matchSlice(spec, existing) == nil {
			return nil
		}
		if err := c.align(ctx, name, props, existing); err != nil && ambiguous(err) {
			return err
		}
		if got, readErr := c.readBack(ctx, name); readErr == nil && matchSlice(spec, got) == nil {
			return nil
		}
		if err := c.start(ctx, name, "replace", props); err != nil {
			return err
		}
	case errors.Is(err, ErrUnitNotFound):
		if err := c.start(ctx, name, "fail", props); err != nil {
			return err
		}
	default:
		if ambiguous(err) {
			return fmt.Errorf("%w: read %s: %v", ErrAmbiguous, name, err)
		}
		return fmt.Errorf("%w: read %s: %v", ErrFailed, name, err)
	}
	got, err := c.readBack(ctx, name)
	if err != nil {
		return err
	}
	if err := matchSlice(spec, got); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrFailed, name, err)
	}
	return nil
}

func (c *Client) readBack(ctx context.Context, name string) (map[string]interface{}, error) {
	got, err := c.api.GetUnitPropertiesContext(ctx, name)
	if err != nil {
		if ambiguous(err) || errors.Is(err, ErrUnitNotFound) {
			return nil, fmt.Errorf("%w: read back %s: %v", ErrAmbiguous, name, err)
		}
		return nil, fmt.Errorf("%w: read back %s: %v", ErrFailed, name, err)
	}
	return got, nil
}

func (c *Client) start(ctx context.Context, name, mode string, props []sd.Property) error {
	ch := make(chan string, 1)
	if _, err := c.api.StartTransientUnitContext(ctx, name, mode, props, ch); err != nil {
		if mode == "replace" {
			if ambiguous(err) {
				return fmt.Errorf("%w: replace %s: %v", ErrAmbiguous, name, err)
			}
			return fmt.Errorf("%w: replace %s: %v", ErrFailed, name, err)
		}
		if ambiguous(err) {
			return fmt.Errorf("%w: start %s: %v", ErrAmbiguous, name, err)
		}
		again, getErr := c.api.GetUnitPropertiesContext(ctx, name)
		if getErr != nil {
			return fmt.Errorf("%w: start %s: %v", ErrFailed, name, err)
		}
		return c.align(ctx, name, props, again)
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: start %s: %v", ErrAmbiguous, name, ctx.Err())
	case result := <-ch:
		switch result {
		case "done", "skipped":
			return nil
		case "failed":
			return fmt.Errorf("%w: start %s job failed", ErrFailed, name)
		default:
			return fmt.Errorf("%w: start %s job %s", ErrAmbiguous, name, result)
		}
	}
}

func (c *Client) align(ctx context.Context, name string, props []sd.Property, existing map[string]interface{}) error {
	var dirty []sd.Property
	for _, prop := range props {
		if !runtimeSettable(prop.Name) || sameProperty(prop, existing[prop.Name]) {
			continue
		}
		dirty = append(dirty, prop)
	}
	if len(dirty) == 0 {
		return nil
	}
	if err := c.api.SetUnitPropertiesContext(ctx, name, true, dirty...); err != nil {
		if ambiguous(err) {
			return fmt.Errorf("%w: set %s: %v", ErrAmbiguous, name, err)
		}
		return fmt.Errorf("%w: set %s: %v", ErrFailed, name, err)
	}
	return nil
}

func sliceProperties(spec Slice) []sd.Property {
	props := []sd.Property{
		{Name: "Description", Value: godbus.MakeVariant("aic " + spec.Parent)},
		{Name: "DefaultDependencies", Value: godbus.MakeVariant(false)},
		{Name: "MemoryAccounting", Value: godbus.MakeVariant(true)},
		{Name: "CPUAccounting", Value: godbus.MakeVariant(true)},
		{Name: "TasksAccounting", Value: godbus.MakeVariant(true)},
		{Name: "MemoryMax", Value: godbus.MakeVariant(spec.Limits.MemoryBytes)},
		{Name: "MemorySwapMax", Value: godbus.MakeVariant(spec.Limits.SwapBytes)},
		{Name: "TasksMax", Value: godbus.MakeVariant(spec.Limits.Pids)},
		{Name: "CPUQuotaPerSecUSec", Value: godbus.MakeVariant(spec.Limits.CPUMillis * 1000)},
		{Name: "CPUWeight", Value: godbus.MakeVariant(spec.Limits.CPUWeight)},
	}
	if spec.Limits.MemoryLow > 0 {
		props = append(props, sd.Property{Name: "MemoryLow", Value: godbus.MakeVariant(spec.Limits.MemoryLow)})
	}
	if spec.Parent != "" {
		props = append(props, sd.PropSlice(spec.Parent))
	}
	if spec.Parent == "" {
		props[0].Value = godbus.MakeVariant("aic platform.slice")
	}
	return props
}

func matchSlice(spec Slice, got map[string]interface{}) error {
	want := map[string]uint64{
		"MemoryMax":          spec.Limits.MemoryBytes,
		"MemorySwapMax":      spec.Limits.SwapBytes,
		"TasksMax":           spec.Limits.Pids,
		"CPUQuotaPerSecUSec": spec.Limits.CPUMillis * 1000,
		"CPUWeight":          spec.Limits.CPUWeight,
	}
	if spec.Limits.MemoryLow > 0 {
		want["MemoryLow"] = spec.Limits.MemoryLow
	}
	for name, value := range want {
		gotValue, ok := asUint(got[name])
		if !ok || gotValue != value {
			return fmt.Errorf("%s = %v, want %d", name, got[name], value)
		}
	}
	if spec.Parent != "" {
		parent, _ := got["Slice"].(string)
		if parent != spec.Parent {
			return fmt.Errorf("slice parent %q, want %q", parent, spec.Parent)
		}
	}
	return nil
}

// runtimeSettable is the subset SetUnitProperties can change on a live slice.
// DefaultDependencies and the accounting flags are fixed when the unit is started.
func runtimeSettable(name string) bool {
	switch name {
	case "DefaultDependencies", "Description", "MemoryAccounting", "CPUAccounting", "TasksAccounting":
		return false
	default:
		return true
	}
}

func sameProperty(prop sd.Property, got interface{}) bool {
	switch want := prop.Value.Value().(type) {
	case uint64:
		gotValue, ok := asUint(got)
		return ok && gotValue == want
	case bool:
		flag, ok := got.(bool)
		return ok && flag == want
	case string:
		text, ok := got.(string)
		return ok && text == want
	default:
		return false
	}
}

func asUint(v interface{}) (uint64, bool) {
	switch n := v.(type) {
	case uint64:
		return n, true
	case uint32:
		return uint64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case string:
		if parsed, err := strconv.ParseUint(n, 10, 64); err == nil {
			return parsed, true
		}
		duration, err := time.ParseDuration(n)
		if err != nil || duration < 0 {
			return 0, false
		}
		return uint64(duration / time.Microsecond), true
	default:
		return 0, false
	}
}

func ambiguous(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrAmbiguous) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return true
	}
	text := err.Error()
	return strings.Contains(text, "connection closed") || strings.Contains(text, "use of closed network connection")
}

type translatingConn struct{ raw *sd.Conn }

func (c translatingConn) StartTransientUnitContext(ctx context.Context, name string, mode string, properties []sd.Property, ch chan<- string) (int, error) {
	return c.raw.StartTransientUnitContext(ctx, name, mode, properties, ch)
}

func (c translatingConn) SetUnitPropertiesContext(ctx context.Context, name string, runtime bool, properties ...sd.Property) error {
	return c.raw.SetUnitPropertiesContext(ctx, name, runtime, properties...)
}

func (c translatingConn) GetUnitPropertiesContext(ctx context.Context, unit string) (map[string]interface{}, error) {
	// Resource-control properties live on the Slice interface, not the Unit interface.
	props, err := c.raw.GetAllPropertiesContext(ctx, unit)
	if err != nil && (strings.Contains(err.Error(), "NoSuchUnit") || strings.Contains(strings.ToLower(err.Error()), "not found")) {
		return nil, ErrUnitNotFound
	}
	return props, err
}
