package api

import (
	"context"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
)

// Exposures is the catalog the exposure RPC calls.
type Exposures interface {
	Expose(ctx context.Context, req *apiv1.ExposeRequest) (*apiv1.ServiceExposure, error)
	Get(ctx context.Context, id string) (*apiv1.ServiceExposure, error)
	List(ctx context.Context, projectID string) ([]*apiv1.ServiceExposure, error)
	Disable(ctx context.Context, id, key string) (*apiv1.ServiceExposure, error)
	Delete(ctx context.Context, id, key string) (*apiv1.ServiceExposure, error)
}

// ExposureAPI serves exposure commands.
type ExposureAPI struct {
	apiv1.UnimplementedExposureServiceServer
	Exposures Exposures
}

func (s *ExposureAPI) Expose(ctx context.Context, req *apiv1.ExposeRequest) (*apiv1.ExposeResponse, error) {
	row, err := s.Exposures.Expose(ctx, req)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.ExposeResponse{Exposure: row}, nil
}

func (s *ExposureAPI) GetExposure(ctx context.Context, req *apiv1.GetExposureRequest) (*apiv1.GetExposureResponse, error) {
	row, err := s.Exposures.Get(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetExposureResponse{Exposure: row}, nil
}

func (s *ExposureAPI) ListExposures(ctx context.Context, req *apiv1.ListExposuresRequest) (*apiv1.ListExposuresResponse, error) {
	rows, err := s.Exposures.List(ctx, req.GetProjectId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.ListExposuresResponse{Exposures: rows}, nil
}

func (s *ExposureAPI) DisableExposure(ctx context.Context, req *apiv1.DisableExposureRequest) (*apiv1.DisableExposureResponse, error) {
	row, err := s.Exposures.Disable(ctx, req.GetId(), req.GetIdempotencyKey())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.DisableExposureResponse{Exposure: row}, nil
}

func (s *ExposureAPI) DeleteExposure(ctx context.Context, req *apiv1.DeleteExposureRequest) (*apiv1.DeleteExposureResponse, error) {
	row, err := s.Exposures.Delete(ctx, req.GetId(), req.GetIdempotencyKey())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.DeleteExposureResponse{Exposure: row}, nil
}
