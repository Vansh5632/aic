package api

import (
	"context"
	"database/sql"
	"errors"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RuntimeAPI serves environment and job commands.
type RuntimeAPI struct {
	apiv1.UnimplementedEnvironmentServiceServer
	apiv1.UnimplementedJobServiceServer
	Admission *admission.Service
	Loop      *journal.Loop
	Terminals *TerminalAPI
}

func (r *RuntimeAPI) SetConfig(ctx context.Context, req *apiv1.SetConfigRequest) (*apiv1.SetConfigResponse, error) {
	row, err := r.Admission.SetConfig(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetName(), req.GetImage(), req.GetCpuMillis(), req.GetMemoryBytes(), req.GetPids())
	if err != nil {
		return nil, statusFrom(err)
	}
	msg, err := withSupervisor(ctx, r.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.SetConfigResponse{Environment: msg}, nil
}

func (r *RuntimeAPI) Start(ctx context.Context, req *apiv1.StartRequest) (*apiv1.StartResponse, error) {
	if err := r.requireLocalImage(ctx, req.GetProjectId(), req.GetName()); err != nil {
		return nil, err
	}
	row, err := r.Admission.Start(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetName())
	if err != nil {
		return nil, statusFrom(err)
	}
	msg, err := withSupervisor(ctx, r.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.StartResponse{Environment: msg}, nil
}

func (r *RuntimeAPI) Stop(ctx context.Context, req *apiv1.StopRequest) (*apiv1.StopResponse, error) {
	row, err := r.Admission.Stop(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetName(), r.Admission.Durations)
	if err != nil {
		return nil, statusFrom(err)
	}
	if r.Terminals != nil {
		r.Terminals.CloseEnvironment(row.ID)
	}
	msg, err := withSupervisor(ctx, r.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.StopResponse{Environment: msg}, nil
}

func (r *RuntimeAPI) Recreate(ctx context.Context, req *apiv1.RecreateRequest) (*apiv1.RecreateResponse, error) {
	if r.Loop != nil && r.Loop.Runtime != nil {
		if _, err := r.Loop.Runtime.ImageID(ctx, req.GetImage()); err != nil {
			return nil, status.Error(codes.FailedPrecondition, "image is not available locally")
		}
	}
	row, err := r.Admission.Recreate(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetName(), req.GetImage(), req.GetCpuMillis(), req.GetMemoryBytes(), req.GetPids())
	if err != nil {
		return nil, statusFrom(err)
	}
	if r.Terminals != nil {
		r.Terminals.CloseEnvironment(row.ID)
	}
	msg, err := withSupervisor(ctx, r.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.RecreateResponse{Environment: msg}, nil
}

func (r *RuntimeAPI) Delete(ctx context.Context, req *apiv1.DeleteRequest) (*apiv1.DeleteResponse, error) {
	row, err := r.Admission.Delete(ctx, req.GetIdempotencyKey(), req.GetProjectId(), req.GetName(), r.Admission.Durations)
	if err != nil {
		return nil, statusFrom(err)
	}
	if r.Terminals != nil {
		r.Terminals.CloseEnvironment(row.ID)
	}
	msg, err := withSupervisor(ctx, r.Admission, row)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.DeleteResponse{Environment: msg}, nil
}

func (r *RuntimeAPI) CancelAdmission(ctx context.Context, req *apiv1.CancelAdmissionRequest) (*apiv1.CancelAdmissionResponse, error) {
	if err := r.Admission.CancelWaiting(ctx, req.GetProjectId(), req.GetEnvironmentId(), req.GetResourceId()); err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CancelAdmissionResponse{}, nil
}

func (r *RuntimeAPI) Status(ctx context.Context, req *apiv1.StatusRequest) (*apiv1.StatusResponse, error) {
	env, err := r.Admission.EnvironmentByName(ctx, req.GetProjectId(), req.GetName())
	if err != nil {
		return nil, statusFrom(err)
	}
	msg, err := withSupervisor(ctx, r.Admission, env)
	if err != nil {
		return nil, statusFrom(err)
	}
	resp := &apiv1.StatusResponse{Environment: msg}
	job, ok, err := r.Admission.ActiveJob(ctx, env.ID)
	if err != nil {
		return nil, statusFrom(err)
	}
	if ok {
		resp.Job = jobToProto(job)
	}
	runtime, err := r.Admission.DB.Queries().GetLatestRuntime(ctx, env.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, statusFrom(err)
	}
	if err == nil {
		rows, err := r.Admission.DB.Queries().ListMountObservationsByEnvironment(ctx, sqlcgen.ListMountObservationsByEnvironmentParams{
			EnvironmentID: env.ID, ID: runtime.ID,
		})
		if err != nil {
			return nil, statusFrom(err)
		}
		for _, row := range rows {
			resp.Mounts = append(resp.Mounts, &apiv1.MountObservation{
				BindingId: row.BindingID, ResourceId: row.ResourceID, MountTarget: row.MountTarget,
				Access: row.Access, Generation: row.Generation,
			})
		}
	}
	return resp, nil
}

func (r *RuntimeAPI) Submit(ctx context.Context, req *apiv1.SubmitRequest) (*apiv1.SubmitResponse, error) {
	spec := req.GetLaunchSpec()
	if spec == nil || len(spec.GetArgv()) == 0 || req.GetLogMaxBytes() <= 0 {
		return nil, status.Error(codes.InvalidArgument, "launch spec and log_max_bytes are required")
	}
	env, err := r.Admission.EnvironmentByName(ctx, req.GetProjectId(), req.GetEnvironmentName())
	if err != nil {
		return nil, statusFrom(err)
	}
	job, err := r.Admission.SubmitJob(ctx, req.GetIdempotencyKey(), env.ID, req.GetLaunchSpec(), req.GetLogMaxBytes())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.SubmitResponse{Job: jobToProto(job)}, nil
}

func (r *RuntimeAPI) Get(ctx context.Context, req *apiv1.GetRequest) (*apiv1.GetResponse, error) {
	job, err := r.Admission.DB.Queries().GetJob(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetResponse{Job: jobToProto(job)}, nil
}

func (r *RuntimeAPI) Cancel(ctx context.Context, req *apiv1.CancelRequest) (*apiv1.CancelResponse, error) {
	job, err := r.Admission.CancelJob(ctx, req.GetIdempotencyKey(), req.GetId(), r.Admission.Durations)
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CancelResponse{Job: jobToProto(job)}, nil
}

func (r *RuntimeAPI) ReadLog(ctx context.Context, req *apiv1.ReadLogRequest) (*apiv1.ReadLogResponse, error) {
	if r.Loop == nil || r.Loop.Dial == nil || r.Loop.Runtime == nil {
		return nil, status.Error(codes.FailedPrecondition, "log reader is not configured")
	}
	job, err := r.Admission.DB.Queries().GetJob(ctx, req.GetJobId())
	if err != nil {
		return nil, statusFrom(err)
	}
	attempt, err := r.Admission.DB.Queries().GetAttemptByJob(ctx, job.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, status.Error(codes.FailedPrecondition, "job has no attempt")
	}
	if err != nil {
		return nil, statusFrom(err)
	}
	runtime, err := r.Admission.DB.Queries().GetLatestRuntime(ctx, job.EnvironmentID)
	if err != nil || runtime.ContainerID == nil {
		return nil, status.Error(codes.FailedPrecondition, "runtime is not running")
	}
	seen, err := r.Loop.Runtime.Inspect(ctx, *runtime.ContainerID)
	if err != nil || !seen.Running {
		return nil, status.Error(codes.FailedPrecondition, "log reads after the container stops are outside this milestone")
	}
	launcher, closeSession, err := r.Loop.Dial(ctx, *runtime.ContainerID)
	if err != nil {
		return nil, statusFrom(err)
	}
	defer closeSession()
	epoch := uint64(1)
	if session, err := r.Admission.DB.Queries().GetSession(ctx, runtime.ID); err == nil && session.Epoch > 0 {
		epoch = uint64(session.Epoch)
	}
	if _, err := launcher.Hello(ctx, epoch); err != nil {
		return nil, statusFrom(err)
	}
	// The session assigns a request id when this is empty. The job id is shared by concurrent readers.
	data, next, complete, truncated, err := launcher.ReadLog(ctx, "", attempt.ID, req.GetOffset(), req.GetMaxBytes())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.ReadLogResponse{Data: data, NextOffset: next, Complete: complete, Truncated: truncated}, nil
}

func (r *RuntimeAPI) requireLocalImage(ctx context.Context, projectID, name string) error {
	env, err := r.Admission.EnvironmentByName(ctx, projectID, name)
	if err != nil {
		return statusFrom(err)
	}
	if env.DesiredImage == nil || env.DesiredCpuMillis == nil || env.DesiredMemoryBytes == nil || env.DesiredPids == nil {
		return status.Error(codes.FailedPrecondition, "image and limits are required")
	}
	if r.Loop != nil && r.Loop.Runtime != nil {
		if _, err := r.Loop.Runtime.ImageID(ctx, *env.DesiredImage); err != nil {
			return status.Error(codes.FailedPrecondition, "image is not available locally")
		}
	}
	return nil
}

func jobToProto(row sqlcgen.Job) *apiv1.Job {
	job := &apiv1.Job{
		Id: row.ID, EnvironmentId: row.EnvironmentID, ProjectId: row.ProjectID, Status: row.Status,
		Revision: row.Revision, CreatedAt: row.CreatedAt, LogMaxBytes: valueOrZero(row.LogMaxBytes),
	}
	if row.TerminationReason != nil {
		job.TerminationReason = *row.TerminationReason
	}
	if row.ExitCode != nil {
		job.ExitCode = int32(*row.ExitCode)
		job.HasExitCode = true
	}
	if row.StartedAt != nil {
		job.StartedAt = *row.StartedAt
	}
	if row.FinishedAt != nil {
		job.FinishedAt = *row.FinishedAt
	}
	return job
}
