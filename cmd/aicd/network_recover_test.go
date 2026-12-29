package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

type recoverBridge struct {
	view   journal.BridgeView
	name   string
	bridge string
}

type recoverBridges struct {
	mu      sync.Mutex
	byKey   map[string]*recoverBridge
	next    int
	creates int
	removes int
}

func newRecoverBridges() *recoverBridges {
	return &recoverBridges{byKey: map[string]*recoverBridge{}}
}

func (b *recoverBridges) CreateBridge(_ context.Context, spec journal.BridgeSpec) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec := b.byKey[spec.Name]; rec != nil && rec.view.Present {
		return "", fmt.Errorf("network conflict")
	}
	b.next++
	b.creates++
	id := fmt.Sprintf("docker-%d", b.next)
	rec := &recoverBridge{
		view: journal.BridgeView{
			ID: id, Present: true, Subnet: spec.Subnet, ProjectID: spec.ProjectID,
			ResourceID: spec.ResourceID, Generation: spec.Generation,
		},
		name: spec.Name, bridge: spec.Bridge,
	}
	b.index(rec)
	return id, nil
}

func (b *recoverBridges) InspectBridge(_ context.Context, spec journal.BridgeSpec) (journal.BridgeView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec := b.byKey[spec.Name]
	if rec == nil || !rec.view.Present {
		return journal.BridgeView{}, nil
	}
	return rec.view, nil
}

func (b *recoverBridges) RemoveBridge(_ context.Context, name string, _ time.Duration) error {
	return b.remove(name)
}

func (b *recoverBridges) remove(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec := b.byKey[name]
	if rec == nil {
		return nil
	}
	b.removes++
	b.drop(rec)
	return nil
}

func (b *recoverBridges) index(rec *recoverBridge) {
	b.byKey[rec.name] = rec
	b.byKey[rec.view.ID] = rec
	if rec.bridge != "" {
		b.byKey[rec.bridge] = rec
	}
}

func (b *recoverBridges) drop(rec *recoverBridge) {
	delete(b.byKey, rec.name)
	delete(b.byKey, rec.view.ID)
	if rec.bridge != "" {
		delete(b.byKey, rec.bridge)
	}
}

func (b *recoverBridges) hide(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec := b.byKey[name]; rec != nil {
		b.drop(rec)
	}
}

func (b *recoverBridges) replaceForeign(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec := b.byKey[name]
	if rec == nil {
		return
	}
	rec.view.ProjectID = "foreign"
	rec.view.ResourceID = "foreign"
	rec.view.ID = "foreign-docker"
	b.byKey["foreign-docker"] = rec
}

func (b *recoverBridges) present(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec := b.byKey[name]
	return rec != nil && rec.view.Present
}

type recoverFixture struct {
	t       *testing.T
	db      *store.DB
	svc     *networkService
	bridges *recoverBridges
	applyOK bool
}

func newRecoverFixture(t *testing.T) *recoverFixture {
	t.Helper()
	db := openNetworkDB(t)
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	bridges := newRecoverBridges()
	var n int
	f := &recoverFixture{t: t, db: db, bridges: bridges, applyOK: true}
	f.svc = testNetwork(db, bridges, pool, func(body string) ([]byte, error) {
		if !f.applyOK {
			return nil, errors.New("policy refused")
		}
		return listing(body), nil
	}, &n)
	f.svc.QuarantinePriority = "filter - 30"
	f.svc.Quarantine = func(scope network.QuarantineScope) ([]byte, error) {
		if scope.Empty() {
			return []byte(`{"nftables":[]}`), nil
		}
		body, err := network.QuarantineGuard("aic_quarantine", "aic_quarantine_br", "filter - 30", "aicbr", scope)
		if err != nil {
			return nil, err
		}
		return listing(body), nil
	}
	f.svc.Routes = func() ([]network.Interval, error) { return nil, nil }
	f.svc.BridgePresent = func(string) bool { return false }
	return f
}

func (f *recoverFixture) create(name, key string) *apiv1.NetworkResource {
	f.t.Helper()
	row, err := f.svc.CreateNetwork(context.Background(), &apiv1.CreateNetworkRequest{
		IdempotencyKey: key, ProjectId: "p", Name: name, Profile: "INTERNAL",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func (f *recoverFixture) quarantine(id string) {
	f.t.Helper()
	res, err := f.db.Queries().GetNetworkResource(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.svc.noteQuarantine(context.Background(), id, res.Generation, "drift"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *recoverFixture) snapshot(id string) (sqlcgen.NetworkResource, sqlcgen.NetworkInstance, int) {
	f.t.Helper()
	res, err := f.db.Queries().GetNetworkResource(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	inst, err := f.db.Queries().GetNetworkInstance(context.Background(), sqlcgen.GetNetworkInstanceParams{NetworkID: id, Generation: res.Generation})
	if err != nil {
		f.t.Fatal(err)
	}
	rows, err := f.db.Queries().ListOpenQuarantines(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	open := 0
	for _, row := range rows {
		if row.ResourceID == id {
			open++
		}
	}
	return res, inst, open
}

func TestFR73RecoverRecreatesMissingBridgeOnSavedSubnet(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	other := f.create("other", "other")
	_, before, _ := f.snapshot(created.GetId())
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	got, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "recover")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetState() != "READY" || got.GetGeneration() != before.Generation+1 || got.GetQuarantined() {
		t.Fatalf("recovered %+v from generation %d", got, before.Generation)
	}
	_, after, open := f.snapshot(created.GetId())
	if after.Subnet != before.Subnet || after.DockerID == before.DockerID || after.BridgeName != before.BridgeName {
		t.Fatalf("instance before %+v after %+v", before, after)
	}
	if open != 0 {
		t.Fatalf("quarantine stayed open: %d", open)
	}
	if !f.bridges.present(created.GetName()) {
		t.Fatal("recovered bridge is missing")
	}
	otherRes, otherInst, otherOpen := f.snapshot(other.GetId())
	if otherRes.Generation != 1 || otherInst.DockerID == "" || otherOpen != 0 || otherRes.Quarantined != 0 {
		t.Fatalf("other network changed: %+v %+v open=%d", otherRes, otherInst, otherOpen)
	}
}

func TestFR73RecoverLeavesForeignBridgeInPlace(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	before, inst, _ := f.snapshot(created.GetId())
	f.bridges.replaceForeign(created.GetName())
	f.quarantine(created.GetId())
	_, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "recover")
	if err == nil {
		t.Fatal("foreign bridge was recovered")
	}
	after, now, open := f.snapshot(created.GetId())
	if after.Generation != before.Generation || now.DockerID != inst.DockerID || open == 0 {
		t.Fatalf("refusal changed state: %+v %+v open=%d", after, now, open)
	}
	if !f.bridges.present(created.GetName()) || f.bridges.removes != 0 {
		t.Fatal("foreign bridge was removed")
	}
}

func TestVG06RecoverRefusalsLeaveGenerationContainersAndQuarantine(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	ctx := context.Background()
	if err := f.db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Queries().InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
		ID: "b", ProjectID: "p", EnvironmentID: "e", NetworkID: created.GetId(),
		Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	before, inst, open := f.snapshot(created.GetId())

	if _, err := f.svc.RecoverNetwork(ctx, created.GetId(), "running"); err == nil {
		t.Fatal("running environment was recovered")
	}
	after, now, still := f.snapshot(created.GetId())
	if after.Generation != before.Generation || now.DockerID != inst.DockerID || still != open {
		t.Fatalf("running refusal changed state")
	}

	if _, err := f.db.SQL.Exec(`UPDATE environments SET observed_state = 'STOPPED' WHERE id = 'e'`); err != nil {
		t.Fatal(err)
	}
	saved, err := network.ParseCIDR(inst.Subnet)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Routes = func() ([]network.Interval, error) { return []network.Interval{saved}, nil }
	if _, err := f.svc.RecoverNetwork(ctx, created.GetId(), "route"); err == nil {
		t.Fatal("overlapping host route was recovered")
	}
	after, now, still = f.snapshot(created.GetId())
	if after.Generation != before.Generation || now.DockerID != inst.DockerID || still != open {
		t.Fatalf("route refusal changed state")
	}
	f.svc.Routes = func() ([]network.Interval, error) { return nil, nil }

	exportID := "exp"
	if _, err := f.db.Queries().CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{ExportID: &exportID, UpdatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RecoverNetwork(ctx, created.GetId(), "barrier"); !errors.Is(err, store.ErrMaintenance) {
		t.Fatalf("closed barrier: %v", err)
	}
	after, now, still = f.snapshot(created.GetId())
	if after.Generation != before.Generation || now.DockerID != inst.DockerID || still != open {
		t.Fatalf("barrier refusal changed state")
	}
}

func TestFR108RecoverSameKeyResumesAndCrashDoesNotCreateASecondNetwork(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	creates := f.bridges.creates
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	t.Setenv("AIC_FAILPOINT", "after_recover_generation")
	if _, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "recover"); err == nil {
		t.Fatal("failpoint did not stop recover")
	}
	res, err := f.db.Queries().GetNetworkResource(context.Background(), created.GetId())
	if err != nil || res.Generation != 2 || res.State != "RECOVERY_REQUIRED" {
		t.Fatalf("after crash %+v %v", res, err)
	}
	if f.bridges.creates != creates {
		t.Fatalf("crash created a bridge: %d", f.bridges.creates)
	}
	t.Setenv("AIC_FAILPOINT", "")
	got, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "recover")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetGeneration() != 2 || got.GetState() != "READY" || got.GetQuarantined() {
		t.Fatalf("resume %+v", got)
	}
	if f.bridges.creates != creates+1 {
		t.Fatalf("resume created %d bridges", f.bridges.creates-creates)
	}
	again, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "recover")
	if err != nil || again.GetGeneration() != 2 {
		t.Fatalf("same key %+v %v", again, err)
	}
	if f.bridges.creates != creates+1 {
		t.Fatal("same key created another network")
	}
}

func TestVG06RecoverKeepsQuarantineUntilPolicyVerified(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	f.applyOK = false
	if _, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "recover"); err == nil {
		t.Fatal("unverified policy released recover")
	}
	res, _, open := f.snapshot(created.GetId())
	if res.Quarantined == 0 || open == 0 || res.State == "READY" {
		t.Fatalf("quarantine released before policy: %+v open=%d", res, open)
	}
}

func TestFR07RecoverLeavesStorageRowsUnchanged(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	ctx := context.Background()
	if err := f.db.Queries().InsertStorageResource(ctx, sqlcgen.InsertStorageResourceParams{
		ID: "r", ProjectID: "p", Kind: "DATA", State: "READY", Generation: 1,
		BackendObjectID: "r", OwnerUid: 1000, OwnerGid: 1000, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	before, err := f.db.Queries().GetStorageResource(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	if _, err := f.svc.RecoverNetwork(ctx, created.GetId(), "recover"); err != nil {
		t.Fatal(err)
	}
	after, err := f.db.Queries().GetStorageResource(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("storage changed: %+v -> %+v", before, after)
	}
}

func TestFR73RecoverReplacesStoppedRuntimeThroughRecreate(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	ctx := context.Background()
	image, cpu, memory, pids := "img", int64(100), int64(1024), int64(16)
	if err := f.db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "STOPPED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Queries().UpdateEnvironmentConfig(ctx, sqlcgen.UpdateEnvironmentConfigParams{
		DesiredImage: &image, DesiredCpuMillis: &cpu, DesiredMemoryBytes: &memory, DesiredPids: &pids,
		ID: "e", DesiredRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Queries().InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
		ID: "b", ProjectID: "p", EnvironmentID: "e", NetworkID: created.GetId(),
		Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	var keys []string
	f.svc.Recreate = func(_ context.Context, key, projectID, name, gotImage string, gotCPU, gotMemory, gotPids int64) error {
		keys = append(keys, key)
		if projectID != "p" || name != "e" || gotImage != image || gotCPU != cpu || gotMemory != memory || gotPids != pids {
			return fmt.Errorf("recreate args %s %s %s", projectID, name, gotImage)
		}
		_, err := f.db.SQL.Exec(`UPDATE environments SET observed_state = 'ABSENT' WHERE id = 'e'`)
		return err
	}
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	if _, err := f.svc.RecoverNetwork(ctx, created.GetId(), "recover"); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 {
		t.Fatalf("recreate calls %v", keys)
	}
}

// oracle:fr71-recover-own-route
func TestFR71RecoverAllowsTheManagedBridgeConnectedRoute(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	before, inst, _ := f.snapshot(created.GetId())
	saved, err := network.ParseCIDR(inst.Subnet)
	if err != nil {
		t.Fatal(err)
	}
	f.quarantine(created.GetId())
	f.svc.Routes = func() ([]network.Interval, error) { return []network.Interval{saved}, nil }
	f.svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{{Device: inst.BridgeName, Interval: saved}}, nil
	}
	got, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "own-route")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetState() != "READY" || got.GetGeneration() != before.Generation+1 || got.GetQuarantined() {
		t.Fatalf("own connected route blocked recover: %+v", got)
	}
}

// oracle:fr71-recover-own-route
func TestFR71RecoverStillRefusesAForeignOverlappingRoute(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	before, inst, open := f.snapshot(created.GetId())
	saved, err := network.ParseCIDR(inst.Subnet)
	if err != nil {
		t.Fatal(err)
	}
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	_, _, open = f.snapshot(created.GetId())
	f.svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{
			{Device: inst.BridgeName, Interval: saved},
			{Device: "aiclate", Interval: saved},
		}, nil
	}
	if _, err := f.svc.RecoverNetwork(context.Background(), created.GetId(), "foreign-route"); err == nil {
		t.Fatal("foreign overlapping route was recovered")
	}
	after, now, still := f.snapshot(created.GetId())
	if after.Generation != before.Generation || now.DockerID != inst.DockerID || still != open {
		t.Fatalf("foreign route refusal changed state")
	}
}

// oracle:fr71-recover-releases-route-conflict
func TestFR71RecoverReleasesRouteConflictAfterVerifiedRebuild(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	ctx := context.Background()
	f.bridges.hide(created.GetName())
	f.quarantine(created.GetId())
	res, err := f.db.Queries().GetNetworkResource(ctx, created.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.noteQuarantine(ctx, res.ID, res.Generation, reasonRouteConflict); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.RecoverNetwork(ctx, created.GetId(), "recover")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetState() != "READY" || got.GetQuarantined() {
		t.Fatalf("recover left %+v", got)
	}
	rows, err := f.db.Queries().ListOpenQuarantines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ResourceID == created.GetId() {
			t.Fatalf("recover left quarantine %+v", row)
		}
	}
}

// A route conflict leaves the bridge in place, so it is the only quarantine.
func TestFR71RecoverAcceptsANetworkWithOnlyARouteConflict(t *testing.T) {
	f := newRecoverFixture(t)
	created := f.create("net", "create")
	ctx := context.Background()
	res, inst, _ := f.snapshot(created.GetId())
	saved := cidr(t, inst.Subnet)
	own := hostRoute{Device: inst.BridgeName, Interval: saved}
	f.svc.RouteTable = func() ([]hostRoute, error) {
		return []hostRoute{own, {Device: "aiclate", Interval: saved}}, nil
	}
	if err := f.svc.noteRouteConflict(ctx, liveNetwork{res: res, inst: inst}); err != nil {
		t.Fatal(err)
	}

	_, err := f.svc.RecoverNetwork(ctx, created.GetId(), "while-overlapping")
	if err == nil || !strings.Contains(err.Error(), "overlaps a host route") {
		t.Fatalf("recover during the overlap: %v", err)
	}
	after, _, open := f.snapshot(created.GetId())
	if after.State != "DEGRADED" || after.Generation != res.Generation || open != 1 {
		t.Fatalf("refusal changed %+v open=%d", after, open)
	}

	f.svc.RouteTable = func() ([]hostRoute, error) { return []hostRoute{own}, nil }
	got, err := f.svc.RecoverNetwork(ctx, created.GetId(), "after-overlap")
	if err != nil {
		t.Fatal(err)
	}
	_, now, open := f.snapshot(created.GetId())
	if got.GetState() != "READY" || got.GetQuarantined() || open != 0 ||
		got.GetGeneration() != res.Generation+1 || now.Subnet != inst.Subnet {
		t.Fatalf("recovered %+v instance %+v open=%d", got, now, open)
	}
}
