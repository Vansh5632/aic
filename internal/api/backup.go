package api

import (
	"context"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/backup"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// BackupAPI serves export commands.
type BackupAPI struct {
	apiv1.UnimplementedBackupServiceServer
	Exports *backup.Service
}

func (s *BackupAPI) CreateBackup(ctx context.Context, req *apiv1.CreateBackupRequest) (*apiv1.CreateBackupResponse, error) {
	row, err := s.Exports.Create(ctx, req.GetName(), req.GetAcceptMissing())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.CreateBackupResponse{Export: exportToProto(row)}, nil
}

func (s *BackupAPI) GetBackup(ctx context.Context, req *apiv1.GetBackupRequest) (*apiv1.GetBackupResponse, error) {
	row, err := s.Exports.Get(ctx, req.GetId())
	if err != nil {
		return nil, statusFrom(err)
	}
	return &apiv1.GetBackupResponse{Export: exportToProto(row)}, nil
}

func (s *BackupAPI) ListBackups(ctx context.Context, _ *apiv1.ListBackupsRequest) (*apiv1.ListBackupsResponse, error) {
	rows, err := s.Exports.List(ctx)
	if err != nil {
		return nil, statusFrom(err)
	}
	out := &apiv1.ListBackupsResponse{}
	for _, row := range rows {
		out.Exports = append(out.Exports, exportToProto(row))
	}
	return out, nil
}

func exportToProto(row sqlcgen.BackupExport) *apiv1.BackupExport {
	msg := &apiv1.BackupExport{
		Id: row.ID, Name: row.Name, State: row.State, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		FileCount: row.FileCount, ByteCount: row.ByteCount, Failure: row.Failure,
	}
	if row.FinishedAt != nil {
		msg.FinishedAt = *row.FinishedAt
	}
	return msg
}
