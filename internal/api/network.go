package api

import (
	"context"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
)

// Networks is the catalog the network RPC calls. The handler does not open
// SQLite, Docker, or nftables.
type Networks interface {
	CreateNetwork(ctx context.Context, req *apiv1.CreateNetworkRequest) (*apiv1.NetworkResource, error)
	DeleteNetwork(ctx context.Context, id, key string) (*apiv1.NetworkResource, error)
	BindNetwork(ctx context.Context, req *apiv1.BindNetworkRequest) (string, string, error)
	UnbindNetwork(ctx context.Context, req *apiv1.UnbindNetworkRequest) (string, string, error)
	InspectNetwork(ctx context.Context, id string) (*apiv1.NetworkResource, error)
	DeclareService(ctx context.Context, req *apiv1.DeclareServiceRequest) (string, string, error)
	RecoverNetwork(ctx context.Context, id, key string) (*apiv1.NetworkResource, error)
}

// NetworkAPI serves network commands.
type NetworkAPI struct {
	apiv1.UnimplementedNetworkServiceServer
	Networks Networks
}

func (s *NetworkAPI) CreateNetwork(ctx context.Context, req *apiv1.CreateNetworkRequest) (*apiv1.CreateNetworkResponse, error) {
	row, err := s.Networks.CreateNetwork(ctx, req)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CreateNetworkResponse{Network: row}, nil
}

func (s *NetworkAPI) DeleteNetwork(ctx context.Context, req *apiv1.DeleteNetworkRequest) (*apiv1.DeleteNetworkResponse, error) {
	row, err := s.Networks.DeleteNetwork(ctx, req.GetId(), req.GetIdempotencyKey())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.DeleteNetworkResponse{Network: row}, nil
}

func (s *NetworkAPI) BindNetwork(ctx context.Context, req *apiv1.BindNetworkRequest) (*apiv1.BindNetworkResponse, error) {
	id, state, err := s.Networks.BindNetwork(ctx, req)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.BindNetworkResponse{Id: id, State: state}, nil
}

func (s *NetworkAPI) UnbindNetwork(ctx context.Context, req *apiv1.UnbindNetworkRequest) (*apiv1.UnbindNetworkResponse, error) {
	id, state, err := s.Networks.UnbindNetwork(ctx, req)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.UnbindNetworkResponse{Id: id, State: state}, nil
}

func (s *NetworkAPI) InspectNetwork(ctx context.Context, req *apiv1.InspectNetworkRequest) (*apiv1.InspectNetworkResponse, error) {
	row, err := s.Networks.InspectNetwork(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.InspectNetworkResponse{Network: row}, nil
}

func (s *NetworkAPI) DeclareService(ctx context.Context, req *apiv1.DeclareServiceRequest) (*apiv1.DeclareServiceResponse, error) {
	id, alias, err := s.Networks.DeclareService(ctx, req)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.DeclareServiceResponse{Id: id, Alias: alias}, nil
}

func (s *NetworkAPI) RecoverNetwork(ctx context.Context, req *apiv1.RecoverNetworkRequest) (*apiv1.RecoverNetworkResponse, error) {
	row, err := s.Networks.RecoverNetwork(ctx, req.GetId(), req.GetIdempotencyKey())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.RecoverNetworkResponse{Network: row}, nil
}
