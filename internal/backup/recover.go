package backup

import (
	"context"
	"os"
	"path/filepath"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// Recover applies the D3 restart rules. It runs after the database opens.
func (s *Service) Recover(ctx context.Context) error {
	rows, err := s.DB.Queries().ListOpenBackupExports(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		dir := filepath.Join(s.Config.ExportRoot, row.Name)
		if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
			if _, err := Verify(dir); err == nil {
				now := s.stamp()
				if row.State == "CAPTURING" {
					_, _ = s.DB.Queries().UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
						State: "VERIFYING", UpdatedAt: now, ID: row.ID, State_2: "CAPTURING",
					})
					row.State = "VERIFYING"
				}
				_, _ = s.DB.Queries().FinishBackupExport(ctx, sqlcgen.FinishBackupExportParams{
					State: "AVAILABLE", UpdatedAt: now, FinishedAt: &now, ID: row.ID, State_2: row.State,
				})
				_, _ = s.DB.Queries().OpenMaintenanceBarrier(ctx, now)
				continue
			}
		}
		_ = s.fail(ctx, row.ID, errString("export interrupted"))
	}
	barrier, err := s.DB.Queries().GetMaintenanceBarrier(ctx)
	if err != nil {
		return err
	}
	if barrier.Closed != 0 {
		_, err = s.DB.Queries().OpenMaintenanceBarrier(ctx, s.stamp())
	}
	return err
}

type errString string

func (e errString) Error() string { return string(e) }
