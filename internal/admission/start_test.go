package admission

import (
	"context"
	"testing"

	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// The ADR-0011 start rule waits for a new desired revision after a runtime ended.
func TestADR0011StartRequestAdvancesTheRevisionOnce(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	if err := svc.EnsurePolicy(ctx, samplePolicy()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetConfig(ctx, "cfg", "p", "env", "img", 100, 1024, 16); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Start(ctx, "one", "p", "env")
	if err != nil {
		t.Fatal(err)
	}
	set := func(state string) {
		t.Helper()
		if _, err := svc.DB.Queries().UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{ObservedState: state, ID: "e"}); err != nil {
			t.Fatal(err)
		}
	}
	set("RUNNING")
	same, err := svc.Start(ctx, "two", "p", "env")
	if err != nil || same.DesiredRevision != first.DesiredRevision {
		t.Fatalf("a running environment moved to revision %d, err %v", same.DesiredRevision, err)
	}
	set("STOPPED")
	for range 2 {
		again, err := svc.Start(ctx, "three", "p", "env")
		if err != nil || again.DesiredRevision != first.DesiredRevision+1 {
			t.Fatalf("revision %d err %v", again.DesiredRevision, err)
		}
	}
}

// Writing limits is not a start request.
func TestADR0011ConfigWriteDoesNotAuthorizeAStart(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	q := svc.DB.Queries()
	env, err := q.GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if err := q.PutEnvironmentStart(ctx, sqlcgen.PutEnvironmentStartParams{
		EnvironmentID: "e", BootID: "a", DesiredRevision: env.DesiredRevision, Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	next, err := svc.SetConfig(ctx, "cfg", "p", "env", "img", 100, 1024, 16)
	if err != nil {
		t.Fatal(err)
	}
	row, err := q.GetEnvironmentStart(ctx, "e")
	if err != nil || next.DesiredRevision == env.DesiredRevision || row.DesiredRevision != next.DesiredRevision {
		t.Fatalf("start %d environment %d err %v", row.DesiredRevision, next.DesiredRevision, err)
	}
}

// Without a new revision, the job would wait forever for a runtime that ended.
func TestADR0011JobForAnEndedRuntimeRequestsAStart(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	seedLedgerEnv(t, svc)
	q := svc.DB.Queries()
	if err := svc.SetDesired(ctx, "e", "RUNNING", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateEnvironmentObserved(ctx, sqlcgen.UpdateEnvironmentObservedParams{ObservedState: "STOPPED", ID: "e"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitJob(ctx, "job", "e", nil, 0); err != nil {
		t.Fatal(err)
	}
	env, err := q.GetEnvironment(ctx, "e")
	if err != nil || env.DesiredRevision != 3 {
		t.Fatalf("revision %d err %v", env.DesiredRevision, err)
	}
}
