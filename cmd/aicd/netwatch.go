package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// watchNetworks treats events as hints. A hint inspects immediately and does
// not wait for the reconcile period, and it does not run probes. Probes run
// on the operator probe interval.
func watchNetworks(ctx context.Context, nets *networkService, docker *broker.Client, cfg network.DaemonConfig) {
	ticker := time.NewTicker(cfg.Reconcile)
	defer ticker.Stop()
	var last time.Time
	hints := make(chan struct{}, 1)
	note := func() {
		select {
		case hints <- struct{}{}:
		default:
		}
	}
	go func() { _ = docker.WatchHints(ctx, note) }()
	go commandHints(ctx, note, "nft", "monitor")
	go commandHints(ctx, note, "ip", "monitor", "route")
	for {
		select {
		case <-ctx.Done():
			return
		case <-hints:
			// A hint inspects now. It does not move the periodic deadline, or
			// a busy monitor would keep authorization and probes from running.
			nets.checkGuard(ctx)
		case now := <-ticker.C:
			if !network.Due(last, now, cfg.Reconcile, false) {
				continue
			}
			last = now
			switch {
			case !nets.firewallReady.Load():
				nets.retryFirewall(ctx)
			case nets.quarantineWide.Load():
				_ = nets.syncQuarantine(ctx, nil)
			default:
				nets.checkGuard(ctx)
			}
			closed, err := nets.DB.Closed(ctx)
			if err != nil || closed {
				continue
			}
			_ = nets.authorizePending(ctx)
			if nets.Exposures != nil {
				_ = nets.Exposures.Reconcile(ctx)
			}
			tx := func(ctx context.Context, fn func(journal.Queries) error) error {
				return nets.DB.WithTx(ctx, func(q *sqlcgen.Queries) error { return fn(q) })
			}
			_ = journal.ReconcileNetworks(ctx, tx, nets.DB.Queries(), nets.Bridges, cfg.RemoveTimeout, func() (string, string) {
				stamp := time.Now().UTC().Format(time.RFC3339Nano)
				return stamp, stamp
			}, nets.policyVerified)
		}
	}
}

func commandHints(ctx context.Context, note func(), name string, args ...string) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return
	}
	buf := make([]byte, 256)
	for {
		if _, err := out.Read(buf); err != nil {
			return
		}
		note()
	}
}

// watchProbes expires stale observations and runs probes on the operator interval.
func watchProbes(ctx context.Context, nets *networkService, cfg network.DaemonConfig) {
	if cfg.Probe.Interval <= 0 {
		return
	}
	_ = expireObservations(ctx, nets, cfg.Probe.Freshness)
	_ = probeServices(ctx, nets, cfg)
	ticker := time.NewTicker(cfg.Probe.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			closed, err := nets.DB.Closed(ctx)
			if err != nil || closed {
				continue
			}
			_ = expireObservations(ctx, nets, cfg.Probe.Freshness)
			_ = probeServices(ctx, nets, cfg)
		}
	}
}

func expireObservations(ctx context.Context, nets *networkService, freshness time.Duration) error {
	rows, err := nets.DB.Queries().ListProbeTargets(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, row := range rows {
		updated, err := time.Parse(time.RFC3339Nano, row.UpdatedAt)
		if err != nil {
			updated, err = time.Parse(time.RFC3339, row.UpdatedAt)
		}
		if err != nil {
			continue
		}
		health := network.Expire(network.Health{
			State: network.Observation(row.Observation), Success: int(row.SuccessStreak),
			Failure: int(row.FailureStreak), Sequence: row.ProbeSequence,
		}, now.Sub(updated), freshness)
		if health.State == network.Observation(row.Observation) && health.Sequence == row.ProbeSequence {
			continue
		}
		_, _ = nets.DB.Queries().UpdateServiceObservation(ctx, sqlcgen.UpdateServiceObservationParams{
			Observation: string(health.State), UpdatedAt: now.Format(time.RFC3339Nano),
			SuccessStreak: int64(health.Success), FailureStreak: int64(health.Failure), ProbeSequence: health.Sequence,
			ID: row.ID, Generation: row.Generation, ProbeSequence_2: row.ProbeSequence,
		})
	}
	return nil
}

func probeServices(ctx context.Context, nets *networkService, cfg network.DaemonConfig) error {
	text, err := os.ReadFile("/proc/self/cgroup")
	policyText := ""
	if cfg.Dir != "" {
		body, readErr := os.ReadFile(cfg.Dir + "/policy.nft")
		if readErr == nil {
			policyText = string(body)
		}
	}
	allowed := cfg.Probe.Level > 0 && err == nil && network.ProbeAllowed(string(text), cfg.Probe.Cgroup, policyText)
	rows, err := nets.DB.Queries().ListProbeTargets(ctx)
	if err != nil {
		return err
	}
	limit := cfg.Probe.Concurrency
	if limit <= 0 {
		return nil
	}
	sem := make(chan struct{}, limit)
	for _, row := range rows {
		row := row
		sem <- struct{}{}
		go func() {
			defer func() { <-sem }()
			probeOne(ctx, nets, cfg.Probe, row, allowed)
		}()
	}
	for i := 0; i < limit; i++ {
		sem <- struct{}{}
	}
	return nil
}

func probeOne(ctx context.Context, nets *networkService, cfg network.ProbeConfig, row sqlcgen.ListProbeTargetsRow, allowed bool) {
	if row.Observation == string(network.ObsStopped) {
		return
	}
	result := network.ProbeInconclusive
	if allowed && row.AttachmentID != "" && row.SuccessStatus > 0 && row.Address != "" && row.Port > 0 {
		attempt, cancel := context.WithTimeout(ctx, cfg.Timeout)
		var err error
		if row.Protocol == "TCP" {
			err = network.TCPReady(attempt, row.Address, int(row.Port))
		} else {
			err = network.HTTPReady(attempt, row.Address, int(row.Port), row.Path, cfg.BodyLimit, int(row.SuccessStatus))
		}
		cancel()
		if err == nil {
			result = network.ProbeSuccess
		} else if !errors.Is(err, context.DeadlineExceeded) && row.Protocol != "" {
			result = network.ProbeFailed
		}
	}
	health := network.Advance(network.Health{
		State: network.Observation(row.Observation), Success: int(row.SuccessStreak),
		Failure: int(row.FailureStreak), Sequence: row.ProbeSequence,
	}, result, cfg.SuccessThreshold, cfg.FailureThreshold)
	if !allowed || row.AttachmentID == "" || row.SuccessStatus <= 0 {
		health = network.Advance(network.Health{
			State: network.Observation(row.Observation), Sequence: row.ProbeSequence,
		}, network.ProbeInconclusive, cfg.SuccessThreshold, cfg.FailureThreshold)
	}
	_, _ = nets.DB.Queries().UpdateServiceObservation(ctx, sqlcgen.UpdateServiceObservationParams{
		Observation: string(health.State), UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SuccessStreak: int64(health.Success), FailureStreak: int64(health.Failure), ProbeSequence: health.Sequence,
		ID: row.ID, Generation: row.Generation, ProbeSequence_2: row.ProbeSequence,
	})
}
