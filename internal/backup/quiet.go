package backup

import (
	"context"
	"fmt"
	"strings"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func (s *Service) quiet(ctx context.Context, exportID string, accept map[string]bool) error {
	q := s.DB.Queries()
	var blockers []string
	envs, err := q.ListEnvironments(ctx)
	if err != nil {
		return err
	}
	for _, env := range envs {
		if env.ObservedState != "STOPPED" && env.ObservedState != "ABSENT" {
			blockers = append(blockers, "environment "+env.ID+" is "+env.ObservedState)
		}
	}
	jobs, err := q.ListJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.Status == "STARTING" || job.Status == "RUNNING" || job.Status == "CANCELING" {
			blockers = append(blockers, "job "+job.ID+" is "+job.Status)
		}
	}
	ops, err := q.ListOperations(ctx)
	if err != nil {
		return err
	}
	for _, op := range ops {
		if op.ID == exportID {
			continue
		}
		if op.State == "EXECUTING" || op.State == "UNCERTAIN" {
			blockers = append(blockers, "operation "+op.ID+" is "+op.State)
		}
	}
	resources, err := q.ListStorageResources(ctx)
	if err != nil {
		return err
	}
	for _, res := range resources {
		switch res.State {
		case "READY", "PURGED", "PROVISION_FAILED":
		case "RECOVERY_REQUIRED":
			if !accept[res.ID] {
				blockers = append(blockers, "resource "+res.ID+" is RECOVERY_REQUIRED")
			}
		default:
			blockers = append(blockers, "resource "+res.ID+" is "+res.State)
		}
	}
	nets, err := q.ListNetworkResources(ctx)
	if err != nil {
		return err
	}
	for _, net := range nets {
		switch net.State {
		case "ALLOCATING", "PROVISIONING", "DELETE_REQUESTED", "DELETING":
			blockers = append(blockers, "network "+net.ID+" is "+net.State)
		}
	}
	if s.Docker == nil {
		blockers = append(blockers, "Docker is unavailable")
	} else {
		found, err := s.Docker.ListAIC(ctx)
		if err != nil {
			blockers = append(blockers, "Docker inspection failed")
		} else {
			for _, c := range found {
				seen, err := s.Docker.Inspect(ctx, c.ID)
				if err != nil {
					blockers = append(blockers, "container "+c.ID+" could not be inspected")
					continue
				}
				if seen.Running {
					blockers = append(blockers, "container "+c.ID+" is running")
				}
			}
		}
	}
	if len(blockers) > 0 {
		return fmt.Errorf("%s: %w", strings.Join(blockers, "; "), ErrRejected)
	}
	return nil
}

func snapshotContainers(ctx context.Context, docker Docker) (map[string]string, error) {
	if docker == nil {
		return nil, fmt.Errorf("Docker is unavailable: %w", ErrRejected)
	}
	found, err := docker.ListAIC(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range found {
		seen, err := docker.Inspect(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if seen.Running {
			return nil, fmt.Errorf("container %s is running: %w", c.ID, ErrRejected)
		}
		out[c.ID] = seen.StartedAt
	}
	return out, nil
}

func containersUnchanged(before, after map[string]string) error {
	for id, started := range after {
		prev, ok := before[id]
		if !ok || prev != started {
			return fmt.Errorf("container %s started during the copy: %w", id, ErrRejected)
		}
	}
	return nil
}

var _ = sqlcgen.Environment{}
