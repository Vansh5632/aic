package journal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestIdempotencyFingerprintConflict(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	first, err := Fingerprint(&apiv1.OperationRequest{OperationType: "CREATE_WORKSPACE", Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Fingerprint(&apiv1.OperationRequest{OperationType: "CREATE_WORKSPACE", Name: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(ctx, tx, op("k", first)); err != nil {
		t.Fatal(err)
	}
	_, err = Begin(ctx, tx, op("k", second))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v", err)
	}
}

func TestJournalIntentBeforeExecuting(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	fp, err := Fingerprint(&apiv1.OperationRequest{OperationType: "CREATE_WORKSPACE", Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	begun, err := Begin(ctx, tx, op("k", fp))
	if err != nil {
		t.Fatal(err)
	}
	if begun.Operation.State != string(lifecycle.OpPending) {
		t.Fatalf("state %s", begun.Operation.State)
	}
	authorized, err := Authorize(ctx, tx, begun.Operation, "attempt", "t")
	if err != nil {
		t.Fatal(err)
	}
	if authorized.State != string(lifecycle.OpExecuting) {
		t.Fatalf("state %s", authorized.State)
	}
	ran, err := Run(ctx, tx, authorized, insertEffect{db}, 1, "t2")
	if err != nil {
		t.Fatal(err)
	}
	if ran.State != string(lifecycle.OpSucceeded) {
		t.Fatalf("state %s", ran.State)
	}
}

func TestUncertainCreateIsRetriedWhenAbsent(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	fp, _ := Fingerprint(&apiv1.OperationRequest{OperationType: "CREATE_WORKSPACE", Name: "one"})
	begun, err := Begin(ctx, tx, op("k", fp))
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := Authorize(ctx, tx, begun.Operation, "a1", "t")
	if err != nil {
		t.Fatal(err)
	}
	uncertain, err := Observe(ctx, tx, authorized, lifecycle.OpAmbiguous, 1, "t", "uncertain")
	if err != nil {
		t.Fatal(err)
	}
	effect := &countingEffect{db: db}
	err = Reconcile(ctx, tx, func(ctx context.Context) ([]sqlcgen.Operation, error) {
		return db.Queries().ListOperationsByState(ctx, string(lifecycle.OpUncertain))
	}, absentInspector{}, effect, func() (string, string) { return "a2", "t2" })
	if err != nil {
		t.Fatal(err)
	}
	if effect.calls != 1 {
		t.Fatalf("calls %d", effect.calls)
	}
	got, err := db.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != string(lifecycle.OpSucceeded) {
		t.Fatalf("state %s after %s", got.State, uncertain.State)
	}
}

func TestReconcileClosesAttemptAuditTrailWhenEffectDone(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	fp, err := Fingerprint(&apiv1.OperationRequest{OperationType: "CREATE_WORKSPACE", Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	begun, err := Begin(ctx, tx, op("k", fp))
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := Authorize(ctx, tx, begun.Operation, "a1", "t")
	if err != nil {
		t.Fatal(err)
	}
	if authorized.State != string(lifecycle.OpExecuting) {
		t.Fatalf("state %s", authorized.State)
	}
	err = Reconcile(ctx, tx, func(ctx context.Context) ([]sqlcgen.Operation, error) {
		return db.Queries().ListOperationsByState(ctx, string(lifecycle.OpExecuting))
	}, doneInspector{}, &countingEffect{db: db}, func() (string, string) { return "a2", "t2" })
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.Queries().GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: "k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != string(lifecycle.OpSucceeded) {
		t.Fatalf("state %s", got.State)
	}
	attempt, err := db.Queries().GetOperationAttemptByNumber(ctx, sqlcgen.GetOperationAttemptByNumberParams{
		OperationID: begun.Operation.ID, AttemptNumber: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempt.FinishedAt == nil || *attempt.FinishedAt == "" {
		t.Fatalf("finished_at %#v", attempt.FinishedAt)
	}
	if attempt.Outcome == nil || *attempt.Outcome == "" {
		t.Fatalf("outcome %#v", attempt.Outcome)
	}
}

func TestLaunchIsNotRetried(t *testing.T) {
	db := openDB(t)
	tx := storeTx(db)
	ctx := context.Background()
	fp, _ := Fingerprint(&apiv1.OperationRequest{OperationType: "LAUNCH", TargetId: "job"})
	arg := op("k", fp)
	arg.OperationType = "LAUNCH"
	begun, err := Begin(ctx, tx, arg)
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := Authorize(ctx, tx, begun.Operation, "a1", "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Observe(ctx, tx, authorized, lifecycle.OpAmbiguous, 1, "t", "uncertain"); err != nil {
		t.Fatal(err)
	}
	effect := &countingEffect{db: db}
	err = Reconcile(ctx, tx, func(ctx context.Context) ([]sqlcgen.Operation, error) {
		return db.Queries().ListOperationsByState(ctx, string(lifecycle.OpUncertain))
	}, launchInspector{}, effect, func() (string, string) { return "a2", "t2" })
	if err != nil {
		t.Fatal(err)
	}
	if effect.calls != 0 {
		t.Fatalf("launch was retried %d times", effect.calls)
	}
}

func TestFailpointAfterIntent(t *testing.T) {
	t.Setenv("AIC_FAILPOINT", "after_intent_commit")
	db := openDB(t)
	fp, _ := Fingerprint(&apiv1.OperationRequest{OperationType: "CREATE_WORKSPACE", Name: "one"})
	_, err := Begin(context.Background(), storeTx(db), op("k", fp))
	if !errors.Is(err, ErrCrashed) {
		t.Fatalf("got %v", err)
	}
}

type insertEffect struct{ db *store.DB }

func (e insertEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	return e.db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: op.TargetID, Name: "one", CreatedAt: "t"})
}

type countingEffect struct {
	db    *store.DB
	calls int
}

func (e *countingEffect) Do(ctx context.Context, op sqlcgen.Operation) error {
	e.calls++
	return e.db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: op.TargetID, Name: "one", CreatedAt: "t"})
}

type doneInspector struct{}

func (doneInspector) Inspect(context.Context, sqlcgen.Operation) (Inspection, error) {
	return Inspection{EffectDone: true}, nil
}

type absentInspector struct{}

func (absentInspector) Inspect(context.Context, sqlcgen.Operation) (Inspection, error) {
	return Inspection{SafeToRepeat: true}, nil
}

type launchInspector struct{}

func (launchInspector) Inspect(context.Context, sqlcgen.Operation) (Inspection, error) {
	return Inspection{SafeToRepeat: true}, nil
}

func op(key string, fp []byte) sqlcgen.InsertOperationParams {
	return sqlcgen.InsertOperationParams{
		ID: "op-" + key, ScopeType: "PLATFORM", ScopeID: "platform", IdempotencyKey: key,
		Fingerprint: fp, Payload: fp, OperationType: "CREATE_WORKSPACE", TargetID: "ws", CreatedAt: "t",
	}
}

func storeTx(db *store.DB) Tx {
	return func(ctx context.Context, fn func(Queries) error) error {
		return db.WithTx(ctx, func(q *sqlcgen.Queries) error { return fn(q) })
	}
}

func openDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func migrationsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, "migrations")
		if _, err := os.Stat(filepath.Join(candidate, "001_lifecycle.sql")); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations directory not found")
		}
		dir = parent
	}
}
