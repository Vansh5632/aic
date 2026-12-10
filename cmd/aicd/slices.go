package main

import (
	"context"

	"github.com/vansh5632/aic/internal/systemd"
)

// projectSlices is the journal's view of parent slices. The systemd connection
// stays in this process. The journal does not open D-Bus.
type projectSlices struct {
	client   *systemd.Client
	workload systemd.Limits
}

func (p projectSlices) ControlParent() string { return systemd.ControlSlice }

func (p projectSlices) WorkloadParent(ctx context.Context, projectID string) (string, error) {
	name, err := systemd.ProjectSlice(projectID)
	if err != nil {
		return "", err
	}
	if err := p.client.EnsureSlice(ctx, name, systemd.Slice{Parent: systemd.WorkloadSlice, Limits: p.workload}); err != nil {
		return "", err
	}
	return name, nil
}
