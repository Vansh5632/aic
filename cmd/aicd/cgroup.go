package main

import (
	"context"
	"errors"

	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/systemd"
)

// cgroupBridge reads a container cgroup through Docker's pid and the host cgroupfs.
// It does not open the Docker client itself; the broker client is the only Docker handle.
type cgroupBridge struct{ client *broker.Client }

func (b cgroupBridge) Read(ctx context.Context, containerID string) (journal.CgroupView, error) {
	st, err := b.client.Inspect(ctx, containerID)
	if err != nil {
		return journal.CgroupView{}, err
	}
	if st.Pid <= 0 {
		return journal.CgroupView{}, journal.ErrCgroupAbsent
	}
	rel, err := systemd.CgroupRelative(st.Pid)
	if err != nil {
		if errors.Is(err, systemd.ErrCgroupMissing) {
			return journal.CgroupView{}, journal.ErrCgroupAbsent
		}
		return journal.CgroupView{}, err
	}
	snap, err := systemd.ReadCgroup(systemd.CgroupRoot, rel)
	if err != nil {
		if errors.Is(err, systemd.ErrCgroupMissing) {
			return journal.CgroupView{}, journal.ErrCgroupAbsent
		}
		return journal.CgroupView{}, err
	}
	return journal.CgroupView{
		MemoryMax: snap.MemoryMax, CPUMillis: snap.CPUMillis, PidsMax: snap.PidsMax, SwapMax: snap.SwapMax,
		Unlimited: snap.Unlimited, Controllers: snap.Controllers, SubtreeOK: snap.SubtreeOK, Ancestors: snap.Ancestors,
	}, nil
}
