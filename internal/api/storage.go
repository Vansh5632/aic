package api

import (
	"context"
	"fmt"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// StorageAPI serves project storage commands.
type StorageAPI struct {
	apiv1.UnimplementedStorageServiceServer
	Storage *storage.Service
}

func (s *StorageAPI) CreateResource(ctx context.Context, req *apiv1.CreateResourceRequest) (*apiv1.CreateResourceResponse, error) {
	if req.GetByteQuota() <= 0 || req.GetInodeQuota() <= 0 {
		return nil, statusFrom(fmt.Errorf("byte and inode quotas are required: %w", storage.ErrRejected))
	}
	row, err := s.Storage.CreateResource(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetKind(), req.GetImportPath(), req.GetGitUrl(), req.GetByteQuota(), req.GetInodeQuota())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CreateResourceResponse{Resource: resourceToProto(row)}, nil
}

func (s *StorageAPI) GetResource(ctx context.Context, req *apiv1.GetResourceRequest) (*apiv1.GetResourceResponse, error) {
	row, err := s.Storage.DB.Queries().GetStorageResource(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetResourceResponse{Resource: resourceToProto(row)}, nil
}

func (s *StorageAPI) ListResources(ctx context.Context, req *apiv1.ListResourcesRequest) (*apiv1.ListResourcesResponse, error) {
	rows, err := s.Storage.DB.Queries().ListStorageResourcesByProject(ctx, req.GetProjectId())
	if err != nil {
		return nil, statusFrom(err)
	}
	out := &apiv1.ListResourcesResponse{}
	for _, row := range rows {
		out.Resources = append(out.Resources, resourceToProto(row))
	}
	return out, nil
}

func (s *StorageAPI) DeleteResource(ctx context.Context, req *apiv1.DeleteResourceRequest) (*apiv1.DeleteResourceResponse, error) {
	row, err := s.Storage.DeleteResource(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetResourceId(), req.GetExpectedGeneration(), req.GetDiscardLocalHistory())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.DeleteResourceResponse{Resource: resourceToProto(row)}, nil
}

func (s *StorageAPI) Bind(ctx context.Context, req *apiv1.BindRequest) (*apiv1.BindResponse, error) {
	row, err := s.Storage.Bind(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetEnvironmentId(), req.GetResourceId(), req.GetMountTarget(), req.GetAccessMode(), req.GetExpectedResourceGeneration())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.BindResponse{Binding: bindingToProto(row)}, nil
}

func (s *StorageAPI) Unbind(ctx context.Context, req *apiv1.UnbindRequest) (*apiv1.UnbindResponse, error) {
	row, err := s.Storage.Unbind(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetBindingId(), req.GetExpectedBindingGeneration())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.UnbindResponse{Binding: bindingToProto(row)}, nil
}

func (s *StorageAPI) ListBindings(ctx context.Context, req *apiv1.ListBindingsRequest) (*apiv1.ListBindingsResponse, error) {
	rows, err := s.Storage.DB.Queries().ListStorageBindingsByEnvironment(ctx, sqlcgen.ListStorageBindingsByEnvironmentParams{
		EnvironmentID: req.GetEnvironmentId(), ProjectID: req.GetProjectId(),
	})
	if err != nil {
		return nil, statusFrom(err)
	}
	out := &apiv1.ListBindingsResponse{}
	for _, row := range rows {
		out.Bindings = append(out.Bindings, bindingToProto(row))
	}
	return out, nil
}

func (s *StorageAPI) ChangeOwner(ctx context.Context, req *apiv1.ChangeOwnerRequest) (*apiv1.ChangeOwnerResponse, error) {
	row, err := s.Storage.ChangeOwner(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetResourceId(), req.GetExpectedGeneration())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.ChangeOwnerResponse{Resource: resourceToProto(row)}, nil
}

func resourceToProto(row sqlcgen.StorageResource) *apiv1.StorageResource {
	return &apiv1.StorageResource{
		Id: row.ID, ProjectId: row.ProjectID, Kind: row.Kind, State: row.State,
		Generation: row.Generation, OwnerUid: row.OwnerUid, OwnerGid: row.OwnerGid, CreatedAt: row.CreatedAt,
	}
}

func bindingToProto(row sqlcgen.StorageBinding) *apiv1.StorageBinding {
	return &apiv1.StorageBinding{
		Id: row.ID, ProjectId: row.ProjectID, EnvironmentId: row.EnvironmentID, ResourceId: row.ResourceID,
		MountTarget: row.MountTarget, AccessMode: row.AccessMode, State: row.State,
		Generation: row.Generation, CreatedAt: row.CreatedAt,
	}
}
