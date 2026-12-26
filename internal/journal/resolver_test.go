package journal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

const testResolver = "192.168.121.1"

func resolverStart(t *testing.T, fake *fakeRuntime) (*Loop, context.Context) {
	t.Helper()
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	launcher := &fakeLauncher{instance: "inst"}
	loop := &Loop{
		DB: db, Runtime: fake, Resolver: testResolver,
		Dial: func(context.Context, string) (Launcher, func(), error) {
			return launcher, func() {}, nil
		},
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{LauncherPath: "/aic-launcher"},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	return loop, ctx
}

func TestFR90CreateCopiesTheApprovedResolver(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	seedRunningEnv(t, ctx, db)
	fake := &fakeRuntime{}
	loop := &Loop{
		DB: db, Runtime: fake, Resolver: testResolver,
		Now: func() time.Time { return time.Unix(0, 0).UTC() }, NewID: func() string { return "id" },
		Policy: Policy{LauncherPath: "/aic-launcher"},
	}
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.creates != 1 || fake.last.Resolver != testResolver {
		t.Fatalf("creates %d resolver %q", fake.creates, fake.last.Resolver)
	}
}

func TestVG03MatchingResolverStarts(t *testing.T) {
	fake := &fakeRuntime{
		found:       []Container{{ID: "c1", Running: false, Status: "created"}},
		resolverSet: true,
		dns:         []string{testResolver},
		search:      []string{"."},
	}
	loop, ctx := resolverStart(t, fake)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	env, err := loop.DB.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvRunning) || fake.starts != 1 {
		t.Fatalf("observed %s starts %d", env.ObservedState, fake.starts)
	}
}

func TestFR90StartRefusesAnotherResolver(t *testing.T) {
	fake := &fakeRuntime{
		found:       []Container{{ID: "c1", Running: false, Status: "created"}},
		resolverSet: true,
		dns:         []string{"1.1.1.1"},
		search:      []string{"."},
	}
	loop, ctx := resolverStart(t, fake)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 0 {
		t.Fatalf("starts %d", fake.starts)
	}
	row, err := loop.DB.Queries().GetEnvironmentStart(ctx, "e")
	if err != nil || !strings.Contains(row.EndedReason, "aic env recreate") {
		t.Fatalf("reason %q err %v", row.EndedReason, err)
	}
}

func TestFR90StartRefusesAHostSearchDomain(t *testing.T) {
	fake := &fakeRuntime{
		found:       []Container{{ID: "c1", Running: false, Status: "created"}},
		resolverSet: true,
		dns:         []string{testResolver},
		search:      []string{"example.com"},
	}
	loop, ctx := resolverStart(t, fake)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 0 {
		t.Fatalf("starts %d", fake.starts)
	}
	row, err := loop.DB.Queries().GetEnvironmentStart(ctx, "e")
	if err != nil || !strings.Contains(row.EndedReason, "aic env recreate") {
		t.Fatalf("reason %q err %v", row.EndedReason, err)
	}
}

func TestFR90ResolverInspectErrorDoesNotStart(t *testing.T) {
	fake := &fakeRuntime{
		found:              []Container{{ID: "c1", Running: false, Status: "created"}},
		inspectResolverErr: errors.New("unknown"),
	}
	loop, ctx := resolverStart(t, fake)
	if err := loop.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.starts != 0 {
		t.Fatalf("starts %d", fake.starts)
	}
	env, err := loop.DB.Queries().GetEnvironment(ctx, "e")
	if err != nil {
		t.Fatal(err)
	}
	if env.ObservedState != string(lifecycle.EnvUnknown) {
		t.Fatalf("observed %s", env.ObservedState)
	}
}
