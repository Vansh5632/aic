package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// Endpoint is one inspected container address on a project bridge.
type Endpoint struct {
	IP      string
	MAC     string
	Veth    string
	IfIndex int
}

// EndpointInspector reads the address Docker recorded for one container.
type EndpointInspector interface {
	InspectEndpoint(ctx context.Context, networkName, containerID string) (Endpoint, error)
}

func (l *Loop) finishCreate(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, containerID string) error {
	// The bridge port does not exist until the container starts. Identity is
	// recorded from start, after the veth is visible.
	return l.confirmCreated(ctx, env.ID)
}

// recordConnectedEndpoint inspects the running workload. A connected
// environment stays unconfirmed for jobs until that inspection is stored.
func (l *Loop) recordConnectedEndpoint(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.NetworkOf == nil || runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return nil
	}
	name, err := l.NetworkOf(ctx, env.ID, runtime.Generation)
	if err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	return l.recordAttachment(ctx, env, runtime, name, *runtime.ContainerID)
}

func (l *Loop) recordAttachment(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance, networkName, containerID string) error {
	if l.Endpoints == nil || containerID == "" {
		return fmt.Errorf("connected runtime %s has no endpoint inspection", runtime.ID)
	}
	binding, err := l.DB.Queries().GetWorkloadBinding(ctx, env.ID)
	if err != nil {
		return err
	}
	row, err := l.DB.Queries().GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{
		EnvironmentID: env.ID, Generation: runtime.Generation,
	})
	stamp := l.Now().UTC().Format(time.RFC3339Nano)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A restart in the same generation has a new veth. The retired row is history.
	if err != nil || row.State == "DETACHED_VERIFIED" {
		if err := l.DB.Queries().InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
			ID: l.NewID(), ProjectID: env.ProjectID, EnvironmentID: env.ID, NetworkID: binding.NetworkID,
			RuntimeID: runtime.ID, Generation: runtime.Generation, State: "PREPARING", CreatedAt: stamp,
		}); err != nil {
			return err
		}
		row, err = l.DB.Queries().GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{
			EnvironmentID: env.ID, Generation: runtime.Generation,
		})
		if err != nil {
			return err
		}
	}
	if row.State == "ATTACHED" {
		return nil
	}
	if row.State != "UNKNOWN" && row.State != "PREPARING" {
		if _, err := l.DB.Queries().UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "UNKNOWN", ID: row.ID, State_2: row.State}); err != nil {
			return err
		}
		row.State = "UNKNOWN"
	}
	if row.State == "UNKNOWN" {
		if _, err := l.DB.Queries().UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "PREPARING", ID: row.ID, State_2: "UNKNOWN"}); err != nil {
			return err
		}
		row.State = "PREPARING"
	}
	if _, err := l.DB.Queries().UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "CREATING_RUNTIME", ID: row.ID, State_2: "PREPARING"}); err != nil {
		return err
	}
	seen, err := l.Endpoints.InspectEndpoint(ctx, networkName, containerID)
	if err != nil || seen.IP == "" || seen.MAC == "" || seen.Veth == "" || seen.IfIndex <= 0 {
		_, _ = l.DB.Queries().UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "UNKNOWN", ID: row.ID, State_2: "CREATING_RUNTIME"})
		if seen.IP != "" || seen.MAC != "" || seen.Veth != "" || seen.IfIndex > 0 {
			_, _ = l.DB.Queries().UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
				Ipv4: seen.IP, Mac: seen.MAC, VethName: seen.Veth, VethIndex: int64(seen.IfIndex), ID: row.ID, State: "UNKNOWN",
			})
		}
		return fmt.Errorf("endpoint for %s was not verified", containerID)
	}
	if _, err := l.DB.Queries().UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "VERIFYING", ID: row.ID, State_2: "CREATING_RUNTIME"}); err != nil {
		return err
	}
	if _, err := l.DB.Queries().UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: seen.IP, Mac: seen.MAC, VethName: seen.Veth, VethIndex: int64(seen.IfIndex), ID: row.ID, State: "VERIFYING",
	}); err != nil {
		return err
	}
	if _, err := l.DB.Queries().UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "ATTACHED", ID: row.ID, State_2: "VERIFYING"}); err != nil {
		return err
	}
	return nil
}
