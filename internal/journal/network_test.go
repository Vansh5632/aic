package journal

import (
	"context"
	"errors"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

type fakeBridges struct {
	present bool
	err     error
	created int
	removed int
}

func (f *fakeBridges) CreateBridge(context.Context, BridgeSpec) (string, error) {
	f.created++
	f.present = true
	if f.err != nil {
		return "", f.err
	}
	return "docker-1", nil
}

func (f *fakeBridges) InspectBridge(context.Context, BridgeSpec) (BridgeView, error) {
	if f.err != nil {
		return BridgeView{}, f.err
	}
	return BridgeView{ID: "docker-1", Subnet: "10.210.0.0/26", ProjectID: "p", ResourceID: "n", Generation: "1", Present: f.present}, nil
}

func (f *fakeBridges) RemoveBridge(context.Context, string, time.Duration) error {
	f.removed++
	if f.err != nil {
		return f.err
	}
	f.present = false
	return nil
}

func TestNetworkFailpointAndRelease(t *testing.T) {
	if ReleaseAllowed(Inspection{EffectDone: true}) != true {
		t.Fatal("verified delete did not allow release")
	}
	if ReleaseAllowed(Inspection{SafeToRepeat: true}) || ReleaseAllowed(Inspection{}) || ReleaseAllowed(Inspection{Unavailable: true, EffectDone: true}) {
		t.Fatal("subnet release was allowed without a verified cleanup")
	}
	db := openDB(t)
	ctx := context.Background()
	req := &apiv1.OperationRequest{
		OperationType: opNetworkCreate, TargetId: "n", ProjectId: "p", NetworkName: "n",
		Subnet: "10.210.0.0/26", NetworkProfile: "INTERNAL", ExpectedGeneration: 1,
	}
	payload, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	fp, err := Fingerprint(req)
	if err != nil {
		t.Fatal(err)
	}
	op, err := Begin(ctx, storeTx(db), sqlcgen.InsertOperationParams{
		ID: "op1", ScopeType: "NETWORK", ScopeID: "n", IdempotencyKey: "k",
		Fingerprint: fp, Payload: payload, OperationType: opNetworkCreate, TargetID: "n", CreatedAt: "t",
	})
	if err != nil {
		t.Fatal(err)
	}
	executing, err := Authorize(ctx, storeTx(db), op.Operation, "a", "t")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIC_FAILPOINT", "after_docker_network_create")
	fake := &fakeBridges{}
	_, err = Run(ctx, storeTx(db), executing, bridgeEffect{driver: fake, timeout: time.Second}, 1, "t")
	if !errors.Is(err, ErrCrashed) || fake.created != 1 {
		t.Fatalf("failpoint %v created=%d", err, fake.created)
	}
	t.Setenv("AIC_FAILPOINT", "")
	seen, err := (bridgeEffect{driver: fake, timeout: time.Second}).Inspect(ctx, executing)
	if err != nil || !seen.EffectDone {
		t.Fatalf("inspect %+v %v", seen, err)
	}
	fake.err = errors.New("unavailable")
	seen, err = (bridgeEffect{driver: fake, timeout: time.Second}).Inspect(ctx, executing)
	if err != nil || !seen.Unavailable || seen.SafeToRepeat {
		t.Fatalf("unknown %+v", seen)
	}
}
