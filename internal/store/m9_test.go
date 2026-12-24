package store

import (
	"context"
	"testing"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR66BarrierStartsOpen(t *testing.T) {
	db := openTestDB(t)
	row, err := db.Queries().GetMaintenanceBarrier(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if row.Closed != 0 || row.ExportID != nil {
		t.Fatalf("barrier %+v", row)
	}
	restore, err := db.Queries().GetRestoreState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if restore.Pending != 0 {
		t.Fatalf("restore %+v", restore)
	}
}

func TestFR66ClosedBarrierRejectsOperationInsert(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	exportID := "exp1"
	if _, err := q.CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{
		ExportID: &exportID, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "k",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "PENDING",
		OperationType: "START", TargetID: "e", Revision: 1, CreatedAt: "t",
	})
	if err == nil {
		t.Fatal("operation insert was accepted while the barrier was closed")
	}
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: exportID, ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: "backup",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "PENDING",
		OperationType: "BACKUP_EXPORT", TargetID: exportID, Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatalf("export operation was rejected: %v", err)
	}
}

func TestFR66ClosedBarrierRejectsExecuting(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "op", ScopeType: "PROJECT", ScopeID: "p", IdempotencyKey: "k",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "PENDING",
		OperationType: "START", TargetID: "e", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	exportID := "exp1"
	if _, err := q.CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{
		ExportID: &exportID, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateOperationState(ctx, sqlcgen.UpdateOperationStateParams{
		State: "EXECUTING", ID: "op", Revision: 1,
	}); err == nil {
		t.Fatal("operation moved to EXECUTING while the barrier was closed")
	}
}

func TestFR66ExportTransitionTable(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "exp1", ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: "backup",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "PENDING",
		OperationType: "BACKUP_EXPORT", TargetID: "exp1", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertBackupExport(ctx, sqlcgen.InsertBackupExportParams{
		ID: "exp1", Name: "nightly", State: "CAPTURING", OperationID: "exp1",
		AcceptMissing: "[]", CreatedAt: "t", UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
		State: "AVAILABLE", UpdatedAt: "t2", ID: "exp1", State_2: "CAPTURING",
	}); err == nil {
		t.Fatal("CAPTURING to AVAILABLE was accepted")
	}
	if _, err := q.UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
		State: "VERIFYING", UpdatedAt: "t2", ID: "exp1", State_2: "CAPTURING",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
		State: "AVAILABLE", UpdatedAt: "t3", ID: "exp1", State_2: "VERIFYING",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateBackupExportState(ctx, sqlcgen.UpdateBackupExportStateParams{
		State: "FAILED", UpdatedAt: "t4", ID: "exp1", State_2: "AVAILABLE",
	}); err == nil {
		t.Fatal("AVAILABLE to FAILED was accepted")
	}
}

func TestFR66ExportStartsCapturing(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	q := db.Queries()
	if err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: "exp1", ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: "backup",
		Fingerprint: []byte("fp"), Payload: []byte("p"), State: "PENDING",
		OperationType: "BACKUP_EXPORT", TargetID: "exp1", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	err := q.InsertBackupExport(ctx, sqlcgen.InsertBackupExportParams{
		ID: "exp1", Name: "nightly", State: "AVAILABLE", OperationID: "exp1",
		AcceptMissing: "[]", CreatedAt: "t", UpdatedAt: "t",
	})
	if err == nil {
		t.Fatal("export insert in AVAILABLE was accepted")
	}
}
