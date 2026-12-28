package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

type memBridges struct{}

func (memBridges) CreateBridge(context.Context, journal.BridgeSpec) (string, error) {
	return "docker-1", nil
}
func (memBridges) InspectBridge(_ context.Context, spec journal.BridgeSpec) (journal.BridgeView, error) {
	return journal.BridgeView{ID: "docker-1", Present: true, Subnet: spec.Subnet, ProjectID: spec.ProjectID, ResourceID: spec.ResourceID, Generation: spec.Generation}, nil
}
func (memBridges) RemoveBridge(context.Context, string, time.Duration) error { return nil }

func TestCreateNetworkQuarantinesWhenPolicyFails(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), findMigrations(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	svc := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) { return nil, os.ErrPermission }, &n)
	_, err = svc.CreateNetwork(ctx, &apiv1.CreateNetworkRequest{IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL"})
	if err == nil {
		t.Fatal("unverified policy was treated as success")
	}
	rows, err := db.Queries().ListNetworkInstances(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("instances %d %v", len(rows), err)
	}
	resource, err := db.Queries().GetNetworkResource(ctx, rows[0].NetworkID)
	if err != nil || resource.Quarantined != 1 || resource.State == "READY" {
		t.Fatalf("resource %+v %v", resource, err)
	}
	policy, err := db.Queries().GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: resource.ID, Generation: resource.Generation})
	if err != nil || policy.State == "VERIFIED" || policy.Digest == "applied" || policy.ObservedDigest == "applied" {
		t.Fatalf("policy %+v %v", policy, err)
	}
	reason, err := db.Queries().GetActiveQuarantine(ctx, sqlcgen.GetActiveQuarantineParams{ResourceID: resource.ID, Reason: "policy_unverified"})
	if err != nil || reason.State == "ENFORCED" {
		t.Fatalf("quarantine %+v %v", reason, err)
	}
	occupied, err := db.Queries().ListOccupiedSubnets(ctx)
	if err != nil || len(occupied) != 1 {
		t.Fatalf("subnets %d %v", len(occupied), err)
	}
	_, err = svc.CreateNetwork(ctx, &apiv1.CreateNetworkRequest{IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL"})
	if err == nil {
		t.Fatal("rejected create was retried as a new network")
	}
	occupied, err = db.Queries().ListOccupiedSubnets(ctx)
	if err != nil || len(occupied) != 1 {
		t.Fatalf("retry reserved another subnet: %d %v", len(occupied), err)
	}
	_, err = svc.CreateNetwork(ctx, &apiv1.CreateNetworkRequest{IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNET_ENABLED"})
	if err == nil {
		t.Fatal("conflicting payload was accepted")
	}
	occupied, err = db.Queries().ListOccupiedSubnets(ctx)
	if err != nil || len(occupied) != 1 {
		t.Fatalf("conflict reserved another subnet: %d %v", len(occupied), err)
	}
	if _, err := svc.DeleteNetwork(ctx, resource.ID, "delete-key"); err == nil {
		t.Fatal("unverified provisioning network was deleted")
	}
	occupied, err = db.Queries().ListOccupiedSubnets(ctx)
	if err != nil || len(occupied) != 1 {
		t.Fatalf("delete released an unverified subnet: %d %v", len(occupied), err)
	}
}

func TestObservedAcceptWithoutCoverageStaysUnverified(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	svc := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) {
		return []byte(`{"nftables":[{"rule":{"comment":"open","expr":[{"accept":null}]}}]}`), nil
	}, &n)
	_, err = svc.CreateNetwork(ctx, &apiv1.CreateNetworkRequest{IdempotencyKey: "k", ProjectId: "p", Name: "net", Profile: "INTERNAL"})
	if err == nil {
		t.Fatal("an uncovered accept was verified")
	}
	rows, err := db.Queries().ListNetworkInstances(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("instances %d %v", len(rows), err)
	}
	resource, err := db.Queries().GetNetworkResource(ctx, rows[0].NetworkID)
	if err != nil || resource.State == "READY" || resource.Quarantined != 1 {
		t.Fatalf("resource %+v %v", resource, err)
	}
	policy, err := db.Queries().GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: resource.ID, Generation: 1})
	if err != nil || policy.State == "VERIFIED" {
		t.Fatalf("policy %+v %v", policy, err)
	}
	reason, err := db.Queries().GetActiveQuarantine(ctx, sqlcgen.GetActiveQuarantineParams{ResourceID: resource.ID, Reason: "policy_unverified"})
	if err != nil || reason.State == "ENFORCED" {
		t.Fatalf("quarantine %+v %v", reason, err)
	}
	if _, err := db.SQL.ExecContext(ctx, `UPDATE quarantine_records SET state = 'RELEASED' WHERE id = ?`, reason.ID); err == nil {
		t.Fatal("unlisted quarantine transition was stored")
	}
}

func TestAuthorizeRejectsUncoveredObservation(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e", DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkInstance(ctx, sqlcgen.InsertNetworkInstanceParams{
		ID: "i", ProjectID: "p", NetworkID: "n", Generation: 1, DockerID: "docker-1",
		Subnet: "10.210.0.0/26", BridgeName: "aicbr0123456789", State: "READY", OperationID: "op", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertPolicyInstance(ctx, sqlcgen.InsertPolicyInstanceParams{
		ID: "pol", ProjectID: "p", NetworkID: "n", Generation: 1, Digest: digest, State: "PENDING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
		State: "VERIFIED", Digest: digest, SourceDigest: digest, ObservedDigest: digest, VerifiedAt: "t", ID: "pol", State_2: "PENDING",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "a", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", RuntimeID: "r", Generation: 1, State: "ATTACHED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: "10.210.0.2", Mac: "02:00:00:00:00:01", VethName: "veth1", VethIndex: 10, ID: "a", State: "ATTACHED",
	}); err != nil {
		t.Fatal(err)
	}
	pool, _ := network.ParseCIDR("10.210.0.0/16")
	var n int
	svc := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) {
		return []byte(`{"nftables":[{"rule":{"comment":"open","expr":[{"accept":null}]}}]}`), nil
	}, &n)
	row, err := q.GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{EnvironmentID: "e", Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.authorizeAttachment(ctx, row); err == nil {
		t.Fatal("uncovered observation authorized an endpoint")
	}
	row, err = q.GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{EnvironmentID: "e", Generation: 1})
	if err != nil || row.Authorization == "AUTHORIZED" {
		t.Fatalf("authorization %+v %v", row, err)
	}
	reason, err := q.GetActiveQuarantine(ctx, sqlcgen.GetActiveQuarantineParams{ResourceID: "n", Reason: "endpoint_unverified"})
	if err != nil || reason.State == "ENFORCED" {
		t.Fatalf("quarantine %+v %v", reason, err)
	}
}

func TestDeleteReleasesOnlyAfterBridgeIsGone(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	if err := db.Queries().InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	chosen, err := network.FirstFit(pool, 26, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertSubnetAllocation(ctx, sqlcgen.InsertSubnetAllocationParams{
		ID: "s", ProjectID: "p", NetworkID: "n", StartAddr: int64(chosen.Start), EndAddr: int64(chosen.End),
		Prefix: 26, State: "ALLOCATED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	bridges := &gateBridges{present: true}
	var n int
	svc := testNetwork(db, bridges, pool, func(string) ([]byte, error) { return nil, os.ErrPermission }, &n)
	if _, err := svc.DeleteNetwork(ctx, "n", "k"); err == nil {
		t.Fatal("delete released a bridge that was still present")
	}
	occupied, err := db.Queries().ListOccupiedSubnets(ctx)
	if err != nil || len(occupied) != 1 {
		t.Fatalf("present bridge released the subnet: %d %v", len(occupied), err)
	}
	bridges.present = false
	row, err := svc.DeleteNetwork(ctx, "n", "k2")
	if err != nil || row.GetState() != "DELETED" {
		t.Fatalf("delete %+v %v", row, err)
	}
	occupied, err = db.Queries().ListOccupiedSubnets(ctx)
	if err != nil || len(occupied) != 0 {
		t.Fatalf("absent bridge kept the subnet: %d %v", len(occupied), err)
	}
}

func TestUnbindRejectsLiveAttachment(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e", DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	pool, _ := network.ParseCIDR("10.210.0.0/16")
	var n int
	svc := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) { return nil, os.ErrPermission }, &n)
	if _, _, err := svc.BindNetwork(ctx, &apiv1.BindNetworkRequest{ProjectId: "p", EnvironmentId: "e", NetworkId: "n", Role: "PRIVATE"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "a", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", RuntimeID: "r", Generation: 1, State: "ATTACHED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.UnbindNetwork(ctx, &apiv1.UnbindNetworkRequest{ProjectId: "p", EnvironmentId: "e", NetworkId: "n"}); err == nil {
		t.Fatal("unbind removed a live attachment")
	}
	if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "DETACHING", ID: "a", State_2: "ATTACHED"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentState(ctx, sqlcgen.UpdateAttachmentStateParams{State: "DETACHED_VERIFIED", ID: "a", State_2: "DETACHING"}); err != nil {
		t.Fatal(err)
	}
	id, state, err := svc.UnbindNetwork(ctx, &apiv1.UnbindNetworkRequest{ProjectId: "p", EnvironmentId: "e", NetworkId: "n"})
	if err != nil || state != "REMOVED" || id == "" {
		t.Fatalf("unbind %s %s %v", id, state, err)
	}
}

func TestFR84RetiredAttachmentReleasesAReusedAddress(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e", DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "STOPPED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "a1", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", RuntimeID: "r1", Generation: 1, State: "ATTACHED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: "10.210.0.2", Mac: "02:00:00:00:00:02", VethName: "veth1", VethIndex: 11, ID: "a1", State: "ATTACHED",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
		Authorization: "AUTHORIZED", PolicyGeneration: 1, VerifiedAt: "t", ID: "a1", Authorization_2: "PENDING",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "a2", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", RuntimeID: "r2", Generation: 2, State: "VERIFYING", CreatedAt: "t2",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: "10.210.0.2", Mac: "02:00:00:00:00:02", VethName: "veth2", VethIndex: 12, ID: "a2", State: "VERIFYING",
	}); err == nil {
		t.Fatal("a live attachment kept the reused address")
	}
	pool, _ := network.ParseCIDR("10.210.0.0/16")
	var n int
	svc := testNetwork(db, memBridges{}, pool, nil, &n)
	svc.Apply = nil
	if err := svc.RetireRuntime(ctx, "e", "r1", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: "10.210.0.2", Mac: "02:00:00:00:00:02", VethName: "veth2", VethIndex: 12, ID: "a2", State: "VERIFYING",
	}); err != nil {
		t.Fatal(err)
	}
	old, err := q.GetNetworkAttachment(ctx, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if old.State != "DETACHED_VERIFIED" || old.Authorization != "REVOKED" {
		t.Fatalf("retired attachment %+v", old)
	}
}

func TestDeclareServiceDoesNotReplaceAlias(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e", DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	pool, _ := network.ParseCIDR("10.210.0.0/16")
	var n int
	svc := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) { return nil, os.ErrPermission }, &n)
	req := &apiv1.DeclareServiceRequest{
		ProjectId: "p", EnvironmentId: "e", NetworkId: "n", Port: 80, Protocol: "HTTP", Path: "/health", Alias: "api", SuccessStatus: 200,
	}
	if _, _, err := svc.DeclareService(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.Alias = "other"
	if _, _, err := svc.DeclareService(ctx, req); err == nil {
		t.Fatal("second service definition replaced the first")
	}
}

func TestSnapshotKeepsEveryLiveBridge(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	q := db.Queries()
	resources := []sqlcgen.InsertNetworkResourceParams{
		{ID: "n1", ProjectID: "p", Name: "one", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t"},
		{ID: "n2", ProjectID: "p", Name: "two", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t"},
		{ID: "n3", ProjectID: "p", Name: "gone", Profile: "INTERNAL", State: "DELETED", Generation: 1, CreatedAt: "t"},
	}
	for _, row := range resources {
		if err := q.InsertNetworkResource(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	instances := []sqlcgen.InsertNetworkInstanceParams{
		{ID: "i1", ProjectID: "p", NetworkID: "n1", Generation: 1, DockerID: "d1", Subnet: "10.210.0.0/26", BridgeName: "aicbr0000000001", State: "READY", OperationID: "op1", CreatedAt: "t"},
		{ID: "i2", ProjectID: "p", NetworkID: "n2", Generation: 1, DockerID: "d2", Subnet: "10.210.0.64/26", BridgeName: "aicbr0000000002", State: "READY", OperationID: "op2", CreatedAt: "t"},
		{ID: "i3", ProjectID: "p", NetworkID: "n3", Generation: 1, DockerID: "d3", Subnet: "10.210.0.128/26", BridgeName: "aicbr0000000003", State: "READY", OperationID: "op3", CreatedAt: "t"},
	}
	for _, row := range instances {
		if err := q.InsertNetworkInstance(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	svc := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) { return nil, nil }, &n)
	snap, err := svc.snapshot(ctx, "INTERNAL", "10.210.0.64/26", "aicbr0000000002", nil)
	if err != nil {
		t.Fatal(err)
	}
	text, rules, err := network.Compile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := network.RulesCover(snap, rules); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `ibrname "aicbr0000000001" ip daddr 10.210.0.64/26`) || !strings.Contains(text, `ibrname "aicbr0000000002" ip daddr 10.210.0.0/26`) {
		t.Fatalf("live bridges were not both denied:\n%s", text)
	}
	if strings.Contains(text, "aicbr0000000003") || strings.Contains(text, "10.210.0.128/26") {
		t.Fatal("a deleted bridge stayed in the policy")
	}
}

func testNetwork(db *store.DB, bridges journal.Bridges, pool network.Interval, apply func(string) ([]byte, error), n *int) *networkService {
	svc := &networkService{
		DB: db, Bridges: bridges, Pool: pool, Prefix: 26, BridgePrefix: "aicbr", Timeout: time.Second,
		BootInet: "aic_boot", BootBridge: "aic_boot_br", QuarantineInet: "aic_quarantine", QuarantineBridge: "aic_quarantine_br",
		Hooks:    network.Hooks{InetTable: "aic_filter", InetChain: "c_fwd", InetPriority: "filter - 10", BridgeTable: "aic_guard", BridgeChain: "br_pre", BridgePriority: "dstnat"},
		Resolver: "192.168.121.1", Apply: apply, RetireBoot: func() error { return nil },
		Now: time.Now, NewID: func() string {
			*n++
			return fmt.Sprintf("id-%d", *n)
		},
		Routes:     func() ([]network.Interval, error) { return nil, nil },
		HostAddrs:  func() ([]network.Interval, error) { return nil, nil },
		DockerIPAM: func(context.Context) ([]network.Interval, error) { return nil, nil },
	}
	svc.guardCreates()
	svc.firewallReady.Store(true)
	return svc
}

func openNetworkDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), findMigrations(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	return db
}

type gateBridges struct{ present bool }

func (g *gateBridges) CreateBridge(context.Context, journal.BridgeSpec) (string, error) {
	return "docker-1", nil
}
func (g *gateBridges) InspectBridge(_ context.Context, spec journal.BridgeSpec) (journal.BridgeView, error) {
	return journal.BridgeView{ID: "docker-1", Present: g.present, Subnet: spec.Subnet, ProjectID: spec.ProjectID, ResourceID: spec.ResourceID, Generation: spec.Generation}, nil
}
func (g *gateBridges) RemoveBridge(context.Context, string, time.Duration) error { return nil }

func findMigrations(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, "migrations")
		if _, err := os.Stat(filepath.Join(candidate, "001_lifecycle.sql")); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations directory not found")
		}
		dir = parent
	}
}

// A restart in the same generation has a new veth and may have a new address.
func TestNETRestartGetsANewAttachment(t *testing.T) {
	db := openNetworkDB(t)
	ctx := context.Background()
	q := db.Queries()
	for _, err := range []error{
		q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e", DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "STARTING", CreatedAt: "t"}),
		q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: "t"}),
		q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{ID: "r1", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	pool, _ := network.ParseCIDR("10.210.0.0/16")
	var n int
	svc := testNetwork(db, memBridges{}, pool, nil, &n)
	svc.Apply = nil
	if _, _, err := svc.BindNetwork(ctx, &apiv1.BindNetworkRequest{ProjectId: "p", EnvironmentId: "e", NetworkId: "n", Role: "PRIVATE"}); err != nil {
		t.Fatal(err)
	}
	fake := &restartingRuntime{}
	loop := &journal.Loop{
		DB: db, Runtime: fake, BootID: "a", Attachments: svc, Endpoints: fake,
		NetworkOf: func(context.Context, string, int64) (string, error) { return "net", nil },
		Dial: func(context.Context, string) (journal.Launcher, func(), error) {
			return nil, nil, errors.New("no launcher in this test")
		},
		Now: func() time.Time { return time.Unix(0, 0) }, NewID: svc.NewID,
	}
	// The dial fails after the endpoint is recorded, which is enough here.
	_ = loop.Pass(ctx)
	first, err := q.GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{EnvironmentID: "e", Generation: 1})
	if err != nil || first.State != "ATTACHED" || first.VethIndex != 1 {
		t.Fatalf("first %+v err %v", first, err)
	}
	fake.running = false
	loop.BootID = "b"
	_ = loop.Pass(ctx)
	second, err := q.GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{EnvironmentID: "e", Generation: 1})
	if err != nil || second.ID == first.ID || second.State != "ATTACHED" || second.VethIndex != 2 || second.Authorization != "PENDING" {
		t.Fatalf("second %+v err %v", second, err)
	}
	old, err := q.GetNetworkAttachment(ctx, first.ID)
	if err != nil || old.State != "DETACHED_VERIFIED" || old.Authorization != "REVOKED" {
		t.Fatalf("old %+v err %v", old, err)
	}
}

// restartingRuntime gives the container a new interface on every start.
type restartingRuntime struct {
	journal.Runtime
	running bool
	starts  int
}

func (r *restartingRuntime) Inspect(context.Context, string) (journal.Container, error) {
	return journal.Container{ID: "c1", Running: r.running, StartedAt: fmt.Sprint(r.starts)}, nil
}

func (r *restartingRuntime) FindByLabels(ctx context.Context, _ map[string]string) ([]journal.Container, error) {
	seen, err := r.Inspect(ctx, "c1")
	return []journal.Container{seen}, err
}

func (r *restartingRuntime) Start(context.Context, string) error {
	r.running = true
	r.starts++
	return nil
}

func (r *restartingRuntime) InspectEndpoint(context.Context, string, string) (journal.Endpoint, error) {
	return journal.Endpoint{IP: "10.210.0.2", MAC: "02:00:00:00:00:02", Veth: "veth", IfIndex: r.starts}, nil
}

func (r *restartingRuntime) InspectResolver(context.Context, string) (journal.ResolverInspection, error) {
	return journal.ResolverInspection{Search: []string{"."}}, nil
}
