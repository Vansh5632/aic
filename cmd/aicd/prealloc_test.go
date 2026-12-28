package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func allocNetwork(t *testing.T) (*networkService, *recoverBridges, *int) {
	t.Helper()
	db := openNetworkDB(t)
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	bridges := newRecoverBridges()
	n := 0
	svc := testNetwork(db, bridges, pool, func(body string) ([]byte, error) {
		return listing(body), nil
	}, &n)
	return svc, bridges, &n
}

func createNamed(t *testing.T, svc *networkService, name, key string) *apiv1.NetworkResource {
	t.Helper()
	row, err := svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: key, ProjectId: "p", Name: name, Profile: "INTERNAL",
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func allocatedSubnet(t *testing.T, svc *networkService, id string) string {
	t.Helper()
	res, err := svc.DB.Queries().GetNetworkResource(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := svc.DB.Queries().GetNetworkInstance(context.Background(), sqlcgen.GetNetworkInstanceParams{
		NetworkID: id, Generation: res.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	return inst.Subnet
}

func TestFR71ForeignIPv4RouteSkipsOverlappingSubnet(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	foreign := cidr(t, "10.210.0.0/26")
	svc.Routes = func() ([]network.Interval, error) { return []network.Interval{foreign}, nil }
	row := createNamed(t, svc, "net", "k")
	if got := allocatedSubnet(t, svc, row.GetId()); got != "10.210.0.64/26" {
		t.Fatalf("allocated %s", got)
	}
}

func TestFR71ForeignDockerIPAMSkipsOverlappingSubnet(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	foreign := cidr(t, "10.210.0.0/26")
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		return []network.Interval{foreign}, nil
	}
	row := createNamed(t, svc, "net", "k")
	if got := allocatedSubnet(t, svc, row.GetId()); got != "10.210.0.64/26" {
		t.Fatalf("allocated %s", got)
	}
}

func TestFR71HostAddressOverlapSkipsSubnet(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	host := cidr(t, "10.210.0.0/24")
	svc.HostAddrs = func() ([]network.Interval, error) { return []network.Interval{host}, nil }
	row := createNamed(t, svc, "net", "k")
	if got := allocatedSubnet(t, svc, row.GetId()); got != "10.210.1.0/26" {
		t.Fatalf("allocated %s", got)
	}
}

func TestFR71ControlNetworkOverlapSkipsSubnet(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	control := cidr(t, "10.210.0.0/26")
	svc.ControlNet = func(context.Context) ([]network.Interval, error) {
		return []network.Interval{control}, nil
	}
	row := createNamed(t, svc, "net", "k")
	if got := allocatedSubnet(t, svc, row.GetId()); got != "10.210.0.64/26" {
		t.Fatalf("allocated %s", got)
	}
}

func TestFR71DefaultRouteIsNotAPoolConflict(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	def := cidr(t, "0.0.0.0/0")
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		return []network.Interval{def}, nil
	}
	row := createNamed(t, svc, "net", "k")
	if got := allocatedSubnet(t, svc, row.GetId()); got != "10.210.0.0/26" {
		t.Fatalf("allocated %s", got)
	}
}

func TestFR71NormalManagedBridgeAllocatesNextSubnet(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	first := createNamed(t, svc, "one", "k1")
	inst, err := svc.DB.Queries().GetNetworkInstance(context.Background(), sqlcgen.GetNetworkInstanceParams{
		NetworkID: first.GetId(), Generation: first.GetGeneration(),
	})
	if err != nil {
		t.Fatal(err)
	}
	own := cidr(t, inst.Subnet)
	svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{{Device: inst.BridgeName, Interval: own}}, nil
	}
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		return []network.Interval{own}, nil
	}
	second := createNamed(t, svc, "two", "k2")
	if got := allocatedSubnet(t, svc, first.GetId()); got != "10.210.0.0/26" {
		t.Fatalf("first subnet %s", got)
	}
	if got := allocatedSubnet(t, svc, second.GetId()); got != "10.210.0.64/26" {
		t.Fatalf("second subnet %s", got)
	}
	if second.GetState() != "READY" {
		t.Fatalf("second %+v", second)
	}
}

func TestFR71ReverifyRefusesCreateWhenConflictAppears(t *testing.T) {
	svc, bridges, _ := allocNetwork(t)
	pool := svc.Pool
	calls := 0
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		calls++
		if calls == 1 {
			return nil, nil
		}
		return []network.Interval{pool}, nil
	}
	_, err := svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL",
	})
	if err == nil {
		t.Fatal("a late overlap was created")
	}
	if bridges.creates != 0 {
		t.Fatalf("docker create ran %d times", bridges.creates)
	}
	occupied, err := svc.DB.Queries().ListOccupiedSubnets(context.Background())
	if err != nil || len(occupied) != 1 {
		t.Fatalf("reservation %d %v", len(occupied), err)
	}
}

func TestFR71UnreadableIPAMDoesNotReserve(t *testing.T) {
	svc, bridges, _ := allocNetwork(t)
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		return nil, errors.New("docker did not answer")
	}
	_, err := svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL",
	})
	if err == nil {
		t.Fatal("allocation proceeded without Docker IPAM")
	}
	if bridges.creates != 0 {
		t.Fatalf("docker create ran %d times", bridges.creates)
	}
	occupied, err := svc.DB.Queries().ListOccupiedSubnets(context.Background())
	if err != nil || len(occupied) != 0 {
		t.Fatalf("reservation %d %v", len(occupied), err)
	}
}

type inspectFailBridges struct {
	*recoverBridges
	err error
}

func (b inspectFailBridges) InspectBridge(context.Context, journal.BridgeSpec) (journal.BridgeView, error) {
	return journal.BridgeView{}, b.err
}

type presentForeignBridges struct {
	*recoverBridges
}

func (b presentForeignBridges) InspectBridge(context.Context, journal.BridgeSpec) (journal.BridgeView, error) {
	return journal.BridgeView{
		ID: "foreign-docker", Present: true, Subnet: "10.210.0.0/26",
		ProjectID: "foreign", ResourceID: "foreign", Generation: "9",
	}, nil
}

func pendingCreateSpec(t *testing.T, svc *networkService, key string) journal.BridgeSpec {
	t.Helper()
	req, err := svc.DB.Queries().GetNetworkRequest(context.Background(), sqlcgen.GetNetworkRequestParams{
		ProjectID: "p", OperationType: opNetworkCreate, IdempotencyKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.DB.Queries().GetOperation(context.Background(), req.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := journal.BridgeOf(op)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestFR71UnknownInspectDoesNotCreate(t *testing.T) {
	svc, bridges, _ := allocNetwork(t)
	svc.Bridges = inspectFailBridges{recoverBridges: bridges, err: errors.New("docker did not answer")}
	svc.guardCreates()
	_, err := svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL",
	})
	if err == nil {
		t.Fatal("create proceeded without a bridge inspection")
	}
	if bridges.creates != 0 {
		t.Fatalf("docker create ran %d times", bridges.creates)
	}
}

func TestFR71PresentForeignCandidateDoesNotSkipOverlap(t *testing.T) {
	svc, bridges, _ := allocNetwork(t)
	svc.Bridges = presentForeignBridges{recoverBridges: bridges}
	svc.guardCreates()
	pool := svc.Pool
	calls := 0
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		calls++
		if calls == 1 {
			return nil, nil
		}
		return []network.Interval{pool}, nil
	}
	_, err := svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL",
	})
	if err == nil {
		t.Fatal("a present foreign candidate skipped the overlap check")
	}
	if bridges.creates != 0 {
		t.Fatalf("docker create ran %d times", bridges.creates)
	}
}

func TestFR71SameIdentityCandidateKeepsExistingCreatePath(t *testing.T) {
	svc, _, _ := allocNetwork(t)
	row := createNamed(t, svc, "net", "k")
	spec := pendingCreateSpec(t, svc, "k")
	own := cidr(t, allocatedSubnet(t, svc, row.GetId()))
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		return []network.Interval{own}, nil
	}
	svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{{Device: spec.Bridge, Interval: own}}, nil
	}
	if err := svc.reverifyBeforeCreate(context.Background(), spec); err != nil {
		t.Fatalf("same-identity candidate was treated as a new overlap: %v", err)
	}
}

func TestFR71ReconcileDoesNotCreateWhenOverlapAppears(t *testing.T) {
	svc, bridges, _ := allocNetwork(t)
	svc.Apply = func(string) ([]byte, error) { return nil, errors.New("policy refused") }
	_, err := svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: "k", ProjectId: "p", Name: "held", Profile: "INTERNAL",
	})
	if err == nil {
		t.Fatal("setup treated unverified policy as success")
	}
	bridges.hide("held")
	req, err := svc.DB.Queries().GetNetworkRequest(context.Background(), sqlcgen.GetNetworkRequestParams{
		ProjectID: "p", OperationType: opNetworkCreate, IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.DB.Queries().GetOperation(context.Background(), req.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if op.State != "EXECUTING" && op.State != "UNCERTAIN" {
		t.Fatalf("operation state %s", op.State)
	}
	pool := svc.Pool
	svc.DockerIPAM = func(context.Context) ([]network.Interval, error) {
		return []network.Interval{pool}, nil
	}
	before := bridges.creates
	tx := func(ctx context.Context, fn func(journal.Queries) error) error {
		return svc.DB.WithTx(ctx, func(q *sqlcgen.Queries) error { return fn(q) })
	}
	_ = journal.ReconcileNetworks(context.Background(), tx, svc.DB.Queries(), svc.Bridges, time.Second, func() (string, string) {
		return "id", "t"
	}, svc.policyVerified)
	if bridges.creates != before {
		t.Fatalf("reconcile created a bridge after a late overlap: %d", bridges.creates-before)
	}
}

func TestFR71HostAddressParserKeepsIPv4Prefix(t *testing.T) {
	got, err := intervalsFromAddrs([]net.Addr{
		&net.IPNet{IP: net.ParseIP("10.210.0.9"), Mask: net.CIDRMask(26, 32)},
		&net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != cidr(t, "10.210.0.0/26") {
		t.Fatalf("intervals %+v", got)
	}
}
