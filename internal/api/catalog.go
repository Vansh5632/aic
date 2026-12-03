package api

import (
	"context"
	"database/sql"
	"errors"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Catalog serves workspace, project, and environment records.
type Catalog struct {
	apiv1.UnimplementedCatalogServiceServer
	Admission *admission.Service
}

func (c *Catalog) CreateWorkspace(ctx context.Context, req *apiv1.CreateWorkspaceRequest) (*apiv1.CreateWorkspaceResponse, error) {
	row, err := c.Admission.CreateWorkspace(ctx, req.GetIdempotencyKey(), req.GetName())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CreateWorkspaceResponse{Workspace: workspaceToProto(row)}, nil
}

func (c *Catalog) GetWorkspace(ctx context.Context, req *apiv1.GetWorkspaceRequest) (*apiv1.GetWorkspaceResponse, error) {
	row, err := c.Admission.DB.Queries().GetWorkspace(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetWorkspaceResponse{Workspace: workspaceToProto(row)}, nil
}

func (c *Catalog) ListWorkspaces(ctx context.Context, _ *apiv1.ListWorkspacesRequest) (*apiv1.ListWorkspacesResponse, error) {
	rows, err := c.Admission.DB.Queries().ListWorkspaces(ctx)
	if err != nil {
		return nil, statusFrom(err)
	}
	out := &apiv1.ListWorkspacesResponse{}
	for _, row := range rows {
		out.Workspaces = append(out.Workspaces, workspaceToProto(row))
	}
	return out, nil
}

func (c *Catalog) CreateProject(ctx context.Context, req *apiv1.CreateProjectRequest) (*apiv1.CreateProjectResponse, error) {
	row, err := c.Admission.CreateProject(ctx, req.GetIdempotencyKey(), req.GetWorkspaceId(), req.GetName())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CreateProjectResponse{Project: projectToProto(row)}, nil
}

func (c *Catalog) GetProject(ctx context.Context, req *apiv1.GetProjectRequest) (*apiv1.GetProjectResponse, error) {
	row, err := c.Admission.DB.Queries().GetProject(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetProjectResponse{Project: projectToProto(row)}, nil
}

func (c *Catalog) ListProjects(ctx context.Context, req *apiv1.ListProjectsRequest) (*apiv1.ListProjectsResponse, error) {
	rows, err := c.Admission.DB.Queries().ListProjectsByWorkspace(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, statusFrom(err)
	}
	out := &apiv1.ListProjectsResponse{}
	for _, row := range rows {
		out.Projects = append(out.Projects, projectToProto(row))
	}
	return out, nil
}

func (c *Catalog) CreateEnvironment(ctx context.Context, req *apiv1.CreateEnvironmentRequest) (*apiv1.CreateEnvironmentResponse, error) {
	row, err := c.Admission.CreateEnvironment(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetName())
	if err != nil {
		return nil, statusFrom(err)
	}
	msg, err := withSupervisor(ctx, c.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CreateEnvironmentResponse{Environment: msg}, nil
}

func (c *Catalog) GetEnvironment(ctx context.Context, req *apiv1.GetEnvironmentRequest) (*apiv1.GetEnvironmentResponse, error) {
	row, err := c.Admission.DB.Queries().GetEnvironment(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	msg, err := withSupervisor(ctx, c.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetEnvironmentResponse{Environment: msg}, nil
}

func (c *Catalog) ListEnvironments(ctx context.Context, req *apiv1.ListEnvironmentsRequest) (*apiv1.ListEnvironmentsResponse, error) {
	rows, err := c.Admission.DB.Queries().ListEnvironmentsByProject(ctx, req.GetProjectId())
	if err != nil {
		return nil, statusFrom(err)
	}
	out := &apiv1.ListEnvironmentsResponse{}
	for _, row := range rows {
		msg, err := withSupervisor(ctx, c.Admission, row)
		if err != nil {
			return nil, statusFrom(err)
		}
		out.Environments = append(out.Environments, msg)
	}
	return out, nil
}

func workspaceToProto(row sqlcgen.Workspace) *apiv1.Workspace {
	return &apiv1.Workspace{Id: row.ID, Name: row.Name, CreatedAt: row.CreatedAt}
}

func projectToProto(row sqlcgen.Project) *apiv1.Project {
	return &apiv1.Project{Id: row.ID, WorkspaceId: row.WorkspaceID, Name: row.Name, CreatedAt: row.CreatedAt}
}

func withSupervisor(ctx context.Context, svc *admission.Service, row sqlcgen.Environment) (*apiv1.Environment, error) {
	msg := environmentToProto(row)
	connected, epoch, err := svc.SupervisorStatus(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	msg.SupervisorConnected = connected
	msg.SupervisorEpoch = epoch
	return msg, nil
}

func environmentToProto(row sqlcgen.Environment) *apiv1.Environment {
	return &apiv1.Environment{
		Id: row.ID, ProjectId: row.ProjectID, WorkspaceId: row.WorkspaceID, Name: row.Name,
		DesiredState: row.DesiredState, DesiredRevision: row.DesiredRevision,
		ObservedState: row.ObservedState, CreatedAt: row.CreatedAt,
		DesiredImage: valueOrEmpty(row.DesiredImage), DesiredCpuMillis: valueOrZero(row.DesiredCpuMillis),
		DesiredMemoryBytes: valueOrZero(row.DesiredMemoryBytes), DesiredPids: valueOrZero(row.DesiredPids),
	}
}

func valueOrEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func valueOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func statusFrom(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, admission.ErrNotFound), errors.Is(err, storage.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, journal.ErrConflict), errors.Is(err, admission.ErrAlreadyExists):
		return status.Error(codes.AlreadyExists, err.Error())
	case errors.Is(err, admission.ErrRejected), errors.Is(err, journal.ErrStale), errors.Is(err, storage.ErrRejected), errors.Is(err, journal.ErrFenced), errors.Is(err, storage.ErrIdentity):
		return status.Error(codes.FailedPrecondition, err.Error())
	default:
		if errors.Is(err, sql.ErrNoRows) {
			return status.Error(codes.NotFound, err.Error())
		}
		return status.Error(codes.Internal, err.Error())
	}
}
