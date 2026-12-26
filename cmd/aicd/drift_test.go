package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vansh5632/aic/internal/network"
)

func started(t *testing.T) *startFixture {
	t.Helper()
	f := newStart(t)
	f.start(true)
	return f
}

func (f *startFixture) drift() {
	f.t.Helper()
	if err := f.svc.inspectDriftPass(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func TestVG06AddedRuleQuarantinesEveryNetworkThenRepairs(t *testing.T) {
	f := started(t)
	f.kernel.policy += "    counter accept comment \"extra\"\n"
	f.drift()
	if strings.Contains(f.kernel.policy, "extra") {
		t.Fatal("the added rule stayed")
	}
	if got := f.reasons(); len(got) != 0 {
		t.Fatalf("repair left a quarantine: %v", got)
	}
	if !f.svc.FirewallReady() {
		t.Fatal("starts stayed closed after the repair")
	}
}

func TestVG06RemovedAndReplacedRulesAreRepaired(t *testing.T) {
	for _, change := range []func(string) string{
		func(body string) string {
			return strings.Replace(body, "comment \"managed_terminal\"", "comment \"gone\"", 1)
		},
		func(body string) string {
			return strings.Replace(body, "counter drop comment \"managed_terminal\"", "counter accept comment \"managed_terminal\"", 1)
		},
	} {
		f := started(t)
		f.kernel.policy = change(f.kernel.policy)
		f.drift()
		if err := network.ListingExact(f.kernel.policy, listing(f.kernel.policy)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f.kernel.policy, "gone") || strings.Contains(f.kernel.policy, "accept comment \"managed_terminal\"") {
			t.Fatal("the damaged rule stayed")
		}
	}
}

func TestVG06ChangedChainPriorityIsDrift(t *testing.T) {
	f := started(t)
	f.kernel.policy = strings.Replace(f.kernel.policy, "priority filter - 10", "priority filter - 9", 1)
	f.drift()
	if strings.Contains(f.kernel.policy, "filter - 9") {
		t.Fatal("the changed priority stayed")
	}
}

func TestVG06DeletedQuarantineTableIsReinstalled(t *testing.T) {
	f := started(t)
	f.bridges.missing = "d1"
	f.drift()
	if f.kernel.quarantine == "" {
		t.Fatal("the missing bridge was not blocked")
	}
	f.kernel.quarantine = ""
	f.drift()
	if f.kernel.quarantine == "" {
		t.Fatal("the deleted quarantine table was not put back")
	}
}

func TestVG06TwoIncidentsStayApart(t *testing.T) {
	f := started(t)
	f.bridges.missing = "d1"
	f.kernel.policy += "    counter accept comment \"extra\"\n"
	f.drift()
	got := f.reasons()
	if got["n1/drift"] != "ENFORCED" {
		t.Fatalf("bridge incident %v", got)
	}
	if _, ok := got["n1/policy_drift"]; ok {
		t.Fatalf("rule repair did not finish: %v", got)
	}
	if _, ok := got["n2/policy_drift"]; ok {
		t.Fatalf("rule repair did not finish: %v", got)
	}
}

func TestVG06CrashLeavesQuarantineResumable(t *testing.T) {
	for _, state := range []string{"REQUESTED", "ENFORCING", "ENFORCEMENT_FAILED", "ENFORCED", "RECOVERING"} {
		t.Run(state, func(t *testing.T) {
			f := started(t)
			f.exec(`INSERT INTO quarantine_records (id, scope, resource_id, generation, reason, state, detected_at) VALUES ('q', 'NETWORK', 'n1', 1, 'drift', 'REQUESTED', 't')`)
			switch state {
			case "ENFORCING", "ENFORCEMENT_FAILED", "RECOVERING":
				f.exec(`UPDATE quarantine_records SET state = ? WHERE id = 'q'`, state)
			case "ENFORCED":
				f.exec(`UPDATE quarantine_records SET state = 'ENFORCING' WHERE id = 'q'`)
				f.exec(`UPDATE quarantine_records SET state = 'ENFORCED' WHERE id = 'q'`)
			}
			f.exec(`UPDATE network_resources SET quarantined = 1 WHERE id = 'n1'`)
			if err := f.svc.syncQuarantine(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			if got := f.reasons(); got["n1/drift"] != "ENFORCED" {
				t.Fatalf("%s became %v", state, got)
			}
		})
	}
}

func TestVG06UpdateRacingACheckDoesNotReportDrift(t *testing.T) {
	f := started(t)
	done := make(chan error, 2)
	go func() { _, err := f.svc.applyPolicy(context.Background()); done <- err }()
	go func() { done <- f.svc.inspectDriftPass(context.Background()) }()
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := f.reasons(); len(got) != 0 {
		t.Fatalf("a concurrent update looked like drift: %v", got)
	}
}

func TestVG06NoAnswerBlocksAtTheStaleLimit(t *testing.T) {
	f := started(t)
	f.svc.lastGood.Store(time.Now().Add(-11 * time.Second).UnixNano())
	f.kernel.refuse = "inspect"
	if err := f.svc.inspectDriftPass(context.Background()); err == nil {
		t.Fatal("silence was accepted")
	}
	if f.svc.FirewallReady() {
		t.Fatal("starts stayed open")
	}
	got := f.reasons()
	if got["n1/inspect_unknown"] != "ENFORCED" || got["n2/inspect_unknown"] != "ENFORCED" {
		t.Fatalf("stale silence did not block: %v", got)
	}
	f.kernel.refuse = ""
	f.drift()
	if got := f.reasons(); len(got) != 0 {
		t.Fatalf("a good inspection left the block: %v", got)
	}
}

func TestVG06RepairWaitsWhileTheBarrierIsClosed(t *testing.T) {
	f := started(t)
	f.exec(`UPDATE maintenance_barrier SET closed = 1 WHERE id = 1`)
	before := f.kernel.policy
	f.kernel.policy += "    counter accept comment \"extra\"\n"
	f.drift()
	if !strings.Contains(f.kernel.policy, "extra") {
		t.Fatal("repair ran while the barrier was closed")
	}
	got := f.reasons()
	if got["n1/policy_drift"] != "ENFORCED" || got["n2/policy_drift"] != "ENFORCED" {
		t.Fatalf("detection did not block: %v", got)
	}
	f.exec(`UPDATE maintenance_barrier SET closed = 0 WHERE id = 1`)
	f.kernel.policy = before + "    counter accept comment \"extra\"\n"
	// The stored digest is still the one from before the damage.
	f.drift()
	if strings.Contains(f.kernel.policy, "extra") {
		t.Fatal("repair did not run after the barrier opened")
	}
}
