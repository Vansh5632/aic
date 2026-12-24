package store

import (
	"context"
	"errors"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// ErrMaintenance is returned when a state-changing request is refused because
// the maintenance barrier is closed or a restore is still pending.
var ErrMaintenance = errors.New("maintenance barrier is closed")

// RequireOpen refuses a write while the barrier is closed or a restore is pending.
// The caller holds the transaction that will perform the write.
func RequireOpen(ctx context.Context, q *sqlcgen.Queries) error {
	barrier, err := q.GetMaintenanceBarrier(ctx)
	if err != nil {
		return err
	}
	if barrier.Closed != 0 {
		return ErrMaintenance
	}
	restore, err := q.GetRestoreState(ctx)
	if err != nil {
		return err
	}
	if restore.Pending != 0 {
		return ErrMaintenance
	}
	return nil
}

// Closed reports whether the barrier is closed or a restore is pending.
func (db *DB) Closed(ctx context.Context) (bool, error) {
	err := RequireOpen(ctx, db.Queries())
	if errors.Is(err, ErrMaintenance) {
		return true, nil
	}
	return false, err
}
