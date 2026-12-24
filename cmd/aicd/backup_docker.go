package main

import (
	"context"
	"errors"

	"github.com/vansh5632/aic/internal/backup"
	"github.com/vansh5632/aic/internal/broker"
)

type backupDocker struct {
	client *broker.Client
}

func (d backupDocker) ListAIC(ctx context.Context) ([]backup.Container, error) {
	found, err := d.client.FindByLabelKey(ctx, broker.LabelEnvironment)
	if err != nil {
		return nil, err
	}
	out := make([]backup.Container, 0, len(found))
	for _, item := range found {
		out = append(out, backup.Container{ID: item.ID, Running: item.Running})
	}
	return out, nil
}

func (d backupDocker) Inspect(ctx context.Context, id string) (backup.Container, error) {
	st, err := d.client.Inspect(ctx, id)
	if errors.Is(err, broker.ErrNotFound) {
		return backup.Container{}, backup.ErrNotFound
	}
	if err != nil {
		return backup.Container{}, err
	}
	return backup.Container{ID: id, Running: st.Running, StartedAt: st.StartedAt}, nil
}
