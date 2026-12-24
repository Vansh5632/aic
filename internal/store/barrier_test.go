package store

import (
	"context"
	"errors"
	"testing"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR66RequireOpenWhenBarrierClosed(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := RequireOpen(ctx, db.Queries()); err != nil {
		t.Fatal(err)
	}
	exportID := "exp1"
	if _, err := db.Queries().CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{
		ExportID: &exportID, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := RequireOpen(ctx, db.Queries()); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("got %v", err)
	}
	closed, err := db.Closed(ctx)
	if err != nil || !closed {
		t.Fatalf("closed %v %v", closed, err)
	}
}

func TestFR66RequireOpenWhenRestorePending(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	exportID := "exp1"
	if _, err := db.Queries().SetRestorePending(ctx, sqlcgen.SetRestorePendingParams{
		ExportID: &exportID, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := RequireOpen(ctx, db.Queries()); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("got %v", err)
	}
}
