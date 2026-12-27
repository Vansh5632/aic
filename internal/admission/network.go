package admission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// NetworkReady is the broker-side launch gate. An environment with no
// workload binding is offline and stays admitted. A connected environment
// is admitted only when its attachment is ATTACHED and AUTHORIZED, its policy
// instance is VERIFIED with source and observed digests, and the network is
// not quarantined. ATTACHED with authorization still PENDING is refused.
func (s *Service) NetworkReady(ctx context.Context, environmentID string, generation int64) (bool, error) {
	q := s.DB.Queries()
	binding, err := q.GetWorkloadBinding(ctx, environmentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	if !s.firewallReady() {
		return false, nil
	}
	resource, err := q.GetNetworkResource(ctx, binding.NetworkID)
	if err != nil {
		return false, err
	}
	if resource.Quarantined != 0 {
		return false, nil
	}
	attachment, err := q.GetAttachmentByEnvironment(ctx, sqlcgen.GetAttachmentByEnvironmentParams{EnvironmentID: environmentID, Generation: generation})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if attachment.State != "ATTACHED" || attachment.Authorization != "AUTHORIZED" {
		return false, nil
	}
	policy, err := q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: binding.NetworkID, Generation: resource.Generation})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return policyVerified(policy), nil
}

func (s *Service) firewallReady() bool { return s.FirewallReady == nil || s.FirewallReady() }

func policyVerified(row sqlcgen.PolicyInstance) bool {
	if row.State != "VERIFIED" || len(row.Digest) != 64 || len(row.ObservedDigest) != 64 {
		return false
	}
	if row.Digest == "applied" || row.ObservedDigest == "applied" {
		return false
	}
	return true
}

// NetworkPolicyReady is the gate before a container is created. Offline stays
// ready. A connected environment is ready only when its policy instance is
// VERIFIED and the network is not quarantined. The attachment is checked
// later, after the endpoint has been inspected.
func (s *Service) NetworkPolicyReady(ctx context.Context, environmentID string, generation int64) (bool, error) {
	if generation < 0 {
		return false, fmt.Errorf("generation is required")
	}
	q := s.DB.Queries()
	binding, err := q.GetWorkloadBinding(ctx, environmentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	if !s.firewallReady() {
		return false, nil
	}
	resource, err := q.GetNetworkResource(ctx, binding.NetworkID)
	if err != nil {
		return false, err
	}
	if resource.Quarantined != 0 {
		return false, nil
	}
	policy, err := q.GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: binding.NetworkID, Generation: resource.Generation})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return policyVerified(policy), nil
}

// NetworkName is the Docker network for a connected environment. Offline
// returns an empty name, which the broker keeps as none.
func (s *Service) NetworkName(ctx context.Context, environmentID string, generation int64) (string, error) {
	q := s.DB.Queries()
	if generation < 0 {
		return "", fmt.Errorf("generation is required")
	}
	binding, err := q.GetWorkloadBinding(ctx, environmentID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	resource, err := q.GetNetworkResource(ctx, binding.NetworkID)
	if err != nil {
		return "", err
	}
	instance, err := q.GetNetworkInstance(ctx, sqlcgen.GetNetworkInstanceParams{NetworkID: binding.NetworkID, Generation: resource.Generation})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("network %s has no instance", binding.NetworkID)
		}
		return "", err
	}
	// Docker joins by network id. BridgeName is the host device, which is not
	// a Docker network and must not be passed as the container network mode.
	if instance.DockerID == "" {
		return "", fmt.Errorf("network %s has no docker network id", binding.NetworkID)
	}
	return instance.DockerID, nil
}

// AliasName is the reserved Docker DNS alias for an environment. Empty means
// none is reserved.
func (s *Service) AliasName(ctx context.Context, environmentID string, _ int64) (string, error) {
	alias, err := s.DB.Queries().GetReservedAliasByEnvironment(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return alias, err
}
