package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

type retireLog struct {
	networks []string
}

func (r *retireLog) RetireNetwork(_ context.Context, networkID, _ string, _ time.Time) error {
	r.networks = append(r.networks, networkID)
	return nil
}

func (r *retireLog) Reconcile(context.Context) error { return nil }

func cidr(t *testing.T, text string) network.Interval {
	t.Helper()
	got, err := network.ParseCIDR(text)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFR71ParseHostRoutesKeepsDeviceAndDropsDefault(t *testing.T) {
	body := []byte("Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"aicbr0000000001\t0000D20A\t00000000\t0001\t0\t0\t0\tC0FFFFFF\t0\t0\t0\n" +
		"aiclate\t0000D20A\t00000000\t0001\t0\t0\t100\tC0FFFFFF\t0\t0\t0\n")
	got, err := parseHostRoutes(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("routes %+v", got)
	}
	want := cidr(t, "10.210.0.0/26")
	if got[0].Device != "aicbr0000000001" || got[0].Interval != want {
		t.Fatalf("managed route %+v", got[0])
	}
	if got[1].Device != "aiclate" || got[1].Interval != want {
		t.Fatalf("foreign route %+v", got[1])
	}
}

func TestFR71LateForeignRouteDegradesAndQuarantines(t *testing.T) {
	f := started(t)
	retired := &retireLog{}
	f.svc.Exposures = retired
	own := cidr(t, "10.210.0.0/26")
	other := cidr(t, "10.210.0.64/26")
	f.svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{
			{Device: "aicbr0000000001", Interval: own},
			{Device: "aicbr0000000002", Interval: other},
		}, nil
	}
	f.drift()
	res, err := f.db.Queries().GetNetworkResource(context.Background(), "n1")
	if err != nil || res.State != "READY" || res.Quarantined != 0 {
		t.Fatalf("legitimate connected route was treated as a conflict: %+v %v", res, err)
	}

	f.svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{
			{Device: "aicbr0000000001", Interval: own},
			{Device: "aiclate", Interval: own},
			{Device: "aicbr0000000002", Interval: other},
		}, nil
	}
	f.drift()
	res, err = f.db.Queries().GetNetworkResource(context.Background(), "n1")
	if err != nil || res.State != "DEGRADED" || res.Quarantined == 0 {
		t.Fatalf("competing route left %+v %v", res, err)
	}
	otherRes, err := f.db.Queries().GetNetworkResource(context.Background(), "n2")
	if err != nil || otherRes.State != "READY" || otherRes.Quarantined != 0 {
		t.Fatalf("unaffected network %+v %v", otherRes, err)
	}
	if got := f.reasons(); got["n1/route_conflict"] != "ENFORCED" {
		t.Fatalf("quarantine %v", got)
	}
	if len(retired.networks) != 1 || retired.networks[0] != "n1" {
		t.Fatalf("grants %v", retired.networks)
	}
	if err := f.svc.authorizeAttachment(context.Background(), mustAttachment(t, f)); err == nil {
		t.Fatal("connected admission stayed open")
	}
}

func TestFR71MissingRouteEvidenceIsUnknown(t *testing.T) {
	f := newStart(t)
	f.svc.RouteTable = func() ([]hostRoute, error) { return nil, errors.New("route table unreadable") }
	f.start(false)
	if got := f.reasons(); len(got) != 0 {
		t.Fatalf("missing evidence was treated as a conflict: %v", got)
	}

	f.svc.RouteTable = func() ([]hostRoute, error) { return nil, nil }
	f.start(true)
	f.svc.RouteTable = func() ([]hostRoute, error) { return nil, errors.New("route table unreadable") }
	if err := f.svc.inspectDriftPass(context.Background()); err == nil {
		t.Fatal("silence was accepted")
	}
	if f.svc.FirewallReady() {
		t.Fatal("starts stayed open")
	}
	res, err := f.db.Queries().GetNetworkResource(context.Background(), "n1")
	if err != nil || res.State != "READY" || res.Quarantined != 0 {
		t.Fatalf("missing evidence degraded the network: %+v %v", res, err)
	}
	if got := f.reasons(); len(got) != 0 {
		t.Fatalf("missing evidence quarantined before the stale limit: %v", got)
	}

	f.svc.lastGood.Store(time.Now().Add(-11 * time.Second).UnixNano())
	if err := f.svc.inspectDriftPass(context.Background()); err == nil {
		t.Fatal("stale silence was accepted")
	}
	res, err = f.db.Queries().GetNetworkResource(context.Background(), "n1")
	if err != nil || res.State != "READY" {
		t.Fatalf("stale silence degraded the network: %+v %v", res, err)
	}
	if got := f.reasons(); got["n1/inspect_unknown"] != "ENFORCED" || got["n1/route_conflict"] != "" {
		t.Fatalf("stale silence %v", got)
	}
}

func TestFR71StartupQuarantinesALateForeignRoute(t *testing.T) {
	f := newStart(t)
	own := cidr(t, "10.210.0.0/26")
	other := cidr(t, "10.210.0.64/26")
	f.svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{
			{Device: "aicbr0000000001", Interval: own},
			{Device: "aiclate", Interval: own},
			{Device: "aicbr0000000002", Interval: other},
		}, nil
	}
	f.start(true)
	res, err := f.db.Queries().GetNetworkResource(context.Background(), "n1")
	if err != nil || res.State != "DEGRADED" || res.Quarantined == 0 {
		t.Fatalf("startup left %+v %v", res, err)
	}
}

func mustAttachment(t *testing.T, f *startFixture) sqlcgen.NetworkAttachment {
	t.Helper()
	row, err := f.db.Queries().GetNetworkAttachment(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// oracle:fr71-stale-generation
func TestFR71StaleGenerationRouteConflictIsIgnored(t *testing.T) {
	f := started(t)
	ctx := context.Background()
	res, err := f.db.Queries().GetNetworkResource(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.db.Queries().GetNetworkInstance(ctx, sqlcgen.GetNetworkInstanceParams{NetworkID: "n1", Generation: res.Generation})
	if err != nil {
		t.Fatal(err)
	}
	item := liveNetwork{res: res, inst: inst}
	f.exec(`UPDATE network_resources SET generation = 2 WHERE id = 'n1'`)
	if err := f.svc.noteRouteConflict(ctx, item); err != nil {
		t.Fatal(err)
	}
	got, err := f.db.Queries().GetNetworkResource(ctx, "n1")
	if err != nil || got.Generation != 2 || got.State != "READY" || got.Quarantined != 0 {
		t.Fatalf("stale generation conflict changed %+v %v", got, err)
	}
	if got := f.reasons(); got["n1/route_conflict"] != "" {
		t.Fatalf("stale generation quarantined: %v", got)
	}
}
