package admission

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestNetworkReadyGate(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(db)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "ABSENT", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err := svc.NetworkReady(ctx, "e", 1)
	if err != nil || !ok {
		t.Fatalf("offline ready=%v %v", ok, err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "n", ProjectID: "p", Name: "net", Profile: "INTERNAL", State: "READY", Generation: 1, Quarantined: 0, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
		ID: "b", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkInstance(ctx, sqlcgen.InsertNetworkInstanceParams{
		ID: "i", ProjectID: "p", NetworkID: "n", Generation: 1, DockerID: "dockernet",
		Subnet: "10.210.0.0/26", BridgeName: "aicbr0123456789", State: "READY", OperationID: "op", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if name, err := svc.NetworkName(ctx, "e", 1); err != nil || name != "dockernet" {
		t.Fatalf("workload joined %q via %v", name, err)
	}
	ok, err = svc.NetworkReady(ctx, "e", 1)
	if err != nil || ok {
		t.Fatalf("unattached connected environment was admitted ready=%v %v", ok, err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "a", ProjectID: "p", EnvironmentID: "e", NetworkID: "n", RuntimeID: "r", Generation: 1, State: "ATTACHED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = svc.NetworkReady(ctx, "e", 1)
	if err != nil || ok {
		t.Fatalf("pending authorization was admitted ready=%v %v", ok, err)
	}
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := q.InsertPolicyInstance(ctx, sqlcgen.InsertPolicyInstanceParams{
		ID: "pol", ProjectID: "p", NetworkID: "n", Generation: 1, Digest: "applied", State: "PENDING", CreatedAt: "t",
	}); err == nil {
		t.Fatal("literal applied digest was stored")
	}
	if err := q.InsertPolicyInstance(ctx, sqlcgen.InsertPolicyInstanceParams{
		ID: "pol", ProjectID: "p", NetworkID: "n", Generation: 1, Digest: digest, State: "PENDING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
		Authorization: "AUTHORIZED", PolicyGeneration: 1, VerifiedAt: "t", ID: "a", Authorization_2: "PENDING",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = svc.NetworkReady(ctx, "e", 1)
	if err != nil || ok {
		t.Fatalf("unverified policy was admitted ready=%v %v", ok, err)
	}
	if _, err := q.UpdatePolicyVerification(ctx, sqlcgen.UpdatePolicyVerificationParams{
		State: "VERIFIED", Digest: digest, SourceDigest: digest, ObservedDigest: digest, VerifiedAt: "t", ID: "pol", State_2: "PENDING",
	}); err != nil {
		t.Fatal(err)
	}
	ok, err = svc.NetworkReady(ctx, "e", 1)
	if err != nil || !ok {
		t.Fatalf("verified attachment ready=%v %v", ok, err)
	}
	// VG-06: the saved policy says nothing about this boot.
	open := false
	svc.FirewallReady = func() bool { return open }
	env := sqlcgen.Environment{ID: "e", DesiredState: "RUNNING", ObservedState: "STARTING"}
	if ok, err := svc.NetworkReady(ctx, "e", 1); err != nil || ok {
		t.Fatalf("admitted before the firewall was rebuilt ready=%v %v", ok, err)
	}
	if ok, err := svc.NetworkPolicyReady(ctx, "e", 1); err != nil || ok {
		t.Fatalf("start allowed before the firewall was rebuilt ready=%v %v", ok, err)
	}
	if reason, err := svc.StoppedReason(ctx, env); err != nil || reason == "" {
		t.Fatalf("no reason was reported: %v", err)
	}
	if ok, err := svc.NetworkPolicyReady(ctx, "offline", 1); err != nil || !ok {
		t.Fatalf("an offline environment waits for the firewall ready=%v %v", ok, err)
	}
	open = true
	if ok, err := svc.NetworkPolicyReady(ctx, "e", 1); err != nil || !ok {
		t.Fatalf("ready firewall was refused ready=%v %v", ok, err)
	}
	if _, err := q.SetNetworkQuarantine(ctx, sqlcgen.SetNetworkQuarantineParams{Quarantined: 1, ID: "n"}); err != nil {
		t.Fatal(err)
	}
	ok, err = svc.NetworkReady(ctx, "e", 1)
	if err != nil || ok {
		t.Fatalf("quarantined network was admitted ready=%v %v", ok, err)
	}
}
