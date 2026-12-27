package journal

import (
	"context"
	"fmt"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/protobuf/proto"
)

const (
	opNetworkCreate  = "NETWORK_CREATE"
	opNetworkDelete  = "NETWORK_DELETE"
	opNetworkRecover = "NETWORK_RECOVER"
)

// BridgeSpec is the effect a network create asks the broker to perform.
type BridgeSpec struct {
	Name        string
	ProjectID   string
	ResourceID  string
	Generation  string
	OperationID string
	Subnet      string
	Bridge      string
	Internal    bool
	Timeout     time.Duration
}

// BridgeView is what inspection found.
type BridgeView struct {
	ID         string
	Subnet     string
	ProjectID  string
	ResourceID string
	Generation string
	Present    bool
	Duplicate  bool
}

// Bridges is the broker surface for one network effect.
type Bridges interface {
	CreateBridge(ctx context.Context, spec BridgeSpec) (string, error)
	InspectBridge(ctx context.Context, spec BridgeSpec) (BridgeView, error)
	RemoveBridge(ctx context.Context, name string, timeout time.Duration) error
}

// NewBridgeEffect returns the create and delete effect. Inspection is part of the same value.
func NewBridgeEffect(driver Bridges, timeout time.Duration) Effect {
	return bridgeEffect{driver: driver, timeout: timeout}
}

type bridgeEffect struct {
	driver  Bridges
	timeout time.Duration
}

func (e bridgeEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	spec, err := bridgeSpec(op)
	if err != nil {
		return err
	}
	spec.Timeout = e.timeout
	if op.OperationType == opNetworkDelete {
		if err := e.driver.RemoveBridge(ctx, spec.Name, e.timeout); err != nil {
			return err
		}
		return Hit("after_network_remove")
	}
	if op.OperationType == opNetworkRecover {
		view, err := e.driver.InspectBridge(ctx, spec)
		if err != nil {
			return err
		}
		if view.Present {
			if view.Subnet != spec.Subnet || view.ProjectID != spec.ProjectID || view.ResourceID != spec.ResourceID || view.Generation != spec.Generation {
				return fmt.Errorf("bridge inspection did not match the recovered network")
			}
			return Hit("after_docker_network_create")
		}
	}
	id, err := e.driver.CreateBridge(ctx, spec)
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("bridge create returned an empty id")
	}
	return Hit("after_docker_network_create")
}

func (e bridgeEffect) Inspect(ctx context.Context, op sqlcgen.Operation) (Inspection, error) {
	spec, err := bridgeSpec(op)
	if err != nil {
		return Inspection{}, err
	}
	view, err := e.driver.InspectBridge(ctx, spec)
	if err != nil {
		return Inspection{Unavailable: true}, nil
	}
	if view.Duplicate {
		return Inspection{}, nil
	}
	if op.OperationType == opNetworkDelete {
		if !view.Present {
			return Inspection{EffectDone: true}, nil
		}
		return Inspection{SafeToRepeat: true}, nil
	}
	if !view.Present {
		return Inspection{SafeToRepeat: true}, nil
	}
	if view.Subnet != spec.Subnet || view.ProjectID != spec.ProjectID || view.ResourceID != spec.ResourceID || view.Generation != spec.Generation {
		return Inspection{}, nil
	}
	return Inspection{EffectDone: true}, nil
}

// ReleaseAllowed is true only after a delete inspection says the bridge is gone.
func ReleaseAllowed(seen Inspection) bool {
	return seen.EffectDone && !seen.Unavailable && !seen.SafeToRepeat
}

func bridgeSpec(op sqlcgen.Operation) (BridgeSpec, error) {
	var req apiv1.OperationRequest
	if err := proto.Unmarshal(op.Payload, &req); err != nil {
		return BridgeSpec{}, err
	}
	bridge := req.GetBridgeDevice()
	if bridge == "" {
		bridge = req.GetNetworkName()
	}
	return BridgeSpec{
		Name: req.GetNetworkName(), ProjectID: req.GetProjectId(), ResourceID: req.GetTargetId(),
		Generation: fmt.Sprintf("%d", req.GetExpectedGeneration()), OperationID: op.ID,
		Subnet: req.GetSubnet(), Bridge: bridge, Internal: req.GetNetworkProfile() == "INTERNAL",
	}, nil
}

// BridgeOf returns the bridge effect stored on an operation.
func BridgeOf(op sqlcgen.Operation) (BridgeSpec, error) {
	return bridgeSpec(op)
}

// ReconcileNetworks inspects network creates and deletes that are still open.
// A create whose bridge exists is not complete until verified reports that the
// policy observation passed. A nil verifier leaves that create unconfirmed.
func ReconcileNetworks(ctx context.Context, tx Tx, q Queries, driver Bridges, timeout time.Duration, now func() (string, string), verified func(context.Context, sqlcgen.Operation) (bool, error)) error {
	if driver == nil {
		return nil
	}
	load := func(ctx context.Context) ([]sqlcgen.Operation, error) {
		var out []sqlcgen.Operation
		for _, state := range []string{"EXECUTING", "UNCERTAIN"} {
			rows, err := q.ListOperationsByState(ctx, state)
			if err != nil {
				return nil, err
			}
			for _, op := range rows {
				if op.OperationType == opNetworkCreate || op.OperationType == opNetworkDelete || op.OperationType == opNetworkRecover {
					out = append(out, op)
				}
			}
		}
		return out, nil
	}
	effect := policyGate{inner: bridgeEffect{driver: driver, timeout: timeout}, verified: verified}
	return Reconcile(ctx, tx, load, effect, effect, now)
}

// policyGate keeps a Docker bridge acknowledgement from closing a create
// before the firewall observation has been accepted.
type policyGate struct {
	inner    bridgeEffect
	verified func(context.Context, sqlcgen.Operation) (bool, error)
}

func (p policyGate) Do(ctx context.Context, op sqlcgen.Operation) error {
	return p.inner.Do(ctx, op)
}

func (p policyGate) Inspect(ctx context.Context, op sqlcgen.Operation) (Inspection, error) {
	seen, err := p.inner.Inspect(ctx, op)
	if err != nil || (op.OperationType != opNetworkCreate && op.OperationType != opNetworkRecover) || !seen.EffectDone {
		return seen, err
	}
	if p.verified == nil {
		return Inspection{}, nil
	}
	ok, err := p.verified(ctx, op)
	if err != nil {
		return Inspection{Unavailable: true}, nil
	}
	if !ok {
		return Inspection{}, nil
	}
	return seen, nil
}
