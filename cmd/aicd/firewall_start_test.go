package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// fakeKernel holds the loaded rules and lists them as nftables does.
type fakeKernel struct {
	policy, quarantine string
	guard              bool
	events             []string
	// refuse makes the named step fail; hide drops the narrow quarantine rules
	// from the listing.
	refuse string
	hide   bool
}

var nftMatch = regexp.MustCompile(`(meta iifname|iifname|ibrname|oifname|meta iif|meta oif|iif|oif|ether saddr|ether daddr|ether type|arp saddr ip|ip saddr|ip daddr|tcp dport|udp dport|tcp sport|udp sport|meta skuid|ct state) (\{[^}]*\}|"[^"]*"|\S+)`)

func listing(body string) []byte {
	var rules []map[string]any
	for _, line := range strings.Split(body, "\n") {
		_, comment, ok := strings.Cut(line, ` comment "`)
		if !ok {
			continue
		}
		var expr []any
		for _, m := range nftMatch.FindAllStringSubmatch(line, -1) {
			right := strings.Trim(m[2], `"`)
			var left map[string]any
			words := strings.Fields(m[1])
			switch words[0] {
			case "ether", "ip", "tcp", "udp", "arp":
				left = map[string]any{"payload": map[string]any{"protocol": words[0], "field": strings.Join(words[1:], " ")}}
			case "ct":
				left = map[string]any{"ct": map[string]any{"key": "state"}}
			default:
				left = map[string]any{"meta": map[string]any{"key": words[len(words)-1]}}
			}
			expr = append(expr, map[string]any{"match": map[string]any{"left": left, "right": right}})
		}
		verdict := "drop"
		if strings.Contains(line, " accept ") {
			verdict = "accept"
		}
		expr = append(expr, map[string]any{verdict: nil})
		rules = append(rules, map[string]any{"rule": map[string]any{"comment": strings.TrimSuffix(comment, `"`), "expr": expr}})
	}
	out, _ := json.Marshal(map[string]any{"nftables": rules})
	return out
}

func (k *fakeKernel) step(name string) error {
	k.events = append(k.events, name)
	if k.refuse == name {
		return errors.New(name + " refused")
	}
	return nil
}

// startBridges answers with the bridge that was created, unless a test says
// that network is gone, replaced, or that Docker does not answer.
type startBridges struct {
	memBridges
	missing string
	down    bool
}

func (b *startBridges) InspectBridge(_ context.Context, spec journal.BridgeSpec) (journal.BridgeView, error) {
	if b.down {
		return journal.BridgeView{}, errors.New("docker did not answer")
	}
	if spec.Name == b.missing {
		return journal.BridgeView{}, nil
	}
	return journal.BridgeView{ID: spec.Name, Present: true, Subnet: spec.Subnet, ProjectID: spec.ProjectID, ResourceID: spec.ResourceID, Generation: "1"}, nil
}

type startFixture struct {
	t       *testing.T
	db      *store.DB
	kernel  *fakeKernel
	bridges *startBridges
	svc     *networkService
	current bool
}

// newStart is a host after a reboot: two READY networks in the database, one
// saved endpoint on the first, and only the boot guard in the kernel.
func newStart(t *testing.T) *startFixture {
	t.Helper()
	db := openNetworkDB(t)
	f := &startFixture{t: t, db: db, kernel: &fakeKernel{guard: true}, bridges: &startBridges{}}
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	f.svc = testNetwork(db, f.bridges, pool, func(body string) ([]byte, error) {
		if err := f.kernel.step("policy"); err != nil {
			return nil, err
		}
		f.kernel.policy = body
		return listing(body), nil
	}, &n)
	f.svc.firewallReady.Store(false)
	f.svc.RetireBoot = func() error {
		if err := f.kernel.step("open"); err != nil {
			return err
		}
		f.kernel.guard = false
		return nil
	}
	f.svc.GuardLoaded = func() (bool, error) { return f.kernel.guard, nil }
	f.svc.Quarantine = func(scope network.QuarantineScope) ([]byte, error) {
		if err := f.kernel.step("quarantine"); err != nil {
			return nil, err
		}
		if scope.Empty() {
			f.kernel.quarantine = ""
			return []byte(`{"nftables":[]}`), nil
		}
		body, err := network.QuarantineGuard("aic_quarantine", "aic_quarantine_br", "filter - 30", "aicbr", scope)
		if err != nil {
			return nil, err
		}
		f.kernel.quarantine = body
		if f.kernel.hide && !scope.All {
			return []byte(`{"nftables":[]}`), nil
		}
		return listing(body), nil
	}
	f.svc.EndpointCurrent = func(context.Context, string, string, journal.Endpoint) (bool, error) { return f.current, nil }
	digest := strings.Repeat("a", 64)
	f.exec(`INSERT INTO network_resources (id, project_id, name, profile, state, generation, quarantined, created_at) VALUES
		('n1','p','one','INTERNAL','READY',1,0,'t'), ('n2','p','two','INTERNAL','READY',1,0,'t')`)
	f.exec(`INSERT INTO network_instances (id, project_id, network_id, generation, docker_id, subnet, bridge_name, state, operation_id, created_at) VALUES
		('i1','p','n1',1,'d1','10.210.0.0/26','aicbr0000000001','READY','o1','t'), ('i2','p','n2',1,'d2','10.210.0.64/26','aicbr0000000002','READY','o2','t')`)
	for _, id := range []string{"n1", "n2"} {
		f.exec(`INSERT INTO policy_instances (id, project_id, network_id, generation, digest, source_digest, observed_digest, state, verified_at, created_at)
			VALUES (?, 'p', ?, 1, ?, ?, ?, 'VERIFIED', 't', 't')`, "p"+id, id, digest, digest, digest)
	}
	f.exec(`INSERT INTO environments (id, project_id, workspace_id, name, desired_state, desired_revision, observed_state, created_at) VALUES ('e','p','w','e','RUNNING',1,'RUNNING','t')`)
	f.exec(`INSERT INTO runtime_instances (id, environment_id, project_id, generation, created_at, container_id) VALUES ('rt','e','p',1,'t','c1')`)
	f.exec(`INSERT INTO network_attachments (id, project_id, environment_id, network_id, runtime_id, generation, state, created_at, authorization, ipv4, mac, veth_name, veth_index, role)
		VALUES ('a1','p','e','n1','rt',1,'ATTACHED','t','PENDING','10.210.0.2','02:42:0a:d2:00:02','veth1',41,'WORKLOAD')`)
	return f
}

func (f *startFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.SQL.Exec(query, args...); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
}

func (f *startFixture) start(ok bool) {
	f.t.Helper()
	f.kernel.events = nil
	if err := f.svc.StartFirewall(context.Background()); (err == nil) != ok {
		f.t.Fatalf("start: %v", err)
	}
	if f.svc.FirewallReady() != ok || f.kernel.guard == ok {
		f.t.Fatalf("ready=%v guard=%v, want ready=%v", f.svc.FirewallReady(), f.kernel.guard, ok)
	}
}

func (f *startFixture) reasons() map[string]string {
	f.t.Helper()
	rows, err := f.db.Queries().ListOpenQuarantines(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		out[row.ResourceID+"/"+row.Reason] = row.State
	}
	return out
}

func TestVG06StartupOpensTheGuardLast(t *testing.T) {
	f := newStart(t)
	f.start(true)
	if !slices.Equal(f.kernel.events, []string{"quarantine", "policy", "open"}) {
		t.Fatalf("order %v", f.kernel.events)
	}
	for _, bridge := range []string{"aicbr0000000001", "aicbr0000000002"} {
		if !strings.Contains(f.kernel.policy, bridge) {
			t.Fatalf("policy lacks %s", bridge)
		}
	}
}

func TestVG06StaleEndpointGetsNoAccept(t *testing.T) {
	f := newStart(t)
	f.start(true)
	if strings.Contains(f.kernel.policy, "02:42:0a:d2:00:02") {
		t.Fatal("an interface index from before the reboot became an accept")
	}
	f.current = true
	f.start2()
	if !strings.Contains(f.kernel.policy, "02:42:0a:d2:00:02") {
		t.Fatal("an aicd restart cut off a running environment")
	}
}

// start2 runs the step again in the same boot, with the guard already gone.
func (f *startFixture) start2() {
	f.t.Helper()
	if err := f.svc.StartFirewall(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func TestVG06FailedStepKeepsTheGuard(t *testing.T) {
	for _, step := range []string{"quarantine", "policy", "open"} {
		t.Run(step, func(t *testing.T) {
			f := newStart(t)
			f.kernel.refuse = step
			f.start(false)
			// Creating a network must not remove the guard either.
			if step != "open" {
				if err := f.svc.openGuard(); err != nil || !f.kernel.guard {
					t.Fatalf("guard=%v %v", f.kernel.guard, err)
				}
			}
			f.kernel.refuse = ""
			f.start(true)
		})
	}
}

func TestVG06NoAnswerFromDockerIsNotDrift(t *testing.T) {
	f := newStart(t)
	f.bridges.down = true
	f.start(false)
	if err := f.svc.inspectDrift(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.reasons(); len(got) != 0 {
		t.Fatalf("quarantined without an answer: %v", got)
	}
	f.bridges.down = false
	f.start(true)
}

func TestVG06MissingBridgeBlocksOnlyItsNetwork(t *testing.T) {
	f := newStart(t)
	f.bridges.missing = "d1"
	f.start(true)
	if got := f.reasons(); got["n1/drift"] != "ENFORCED" || len(got) != 1 {
		t.Fatalf("records %v", got)
	}
	q := f.kernel.quarantine
	if !strings.Contains(q, `ibrname "aicbr0000000001"`) || !strings.Contains(q, "10.210.0.0/26") || strings.Contains(q, "aicbr0000000002") || strings.Contains(q, "aicbr*") {
		t.Fatalf("scope:\n%s", q)
	}
	// The record survives the next start, even when the bridge answers again.
	f.bridges.missing = ""
	f.kernel.quarantine, f.kernel.guard = "", true
	f.start(true)
	if f.reasons()["n1/drift"] != "ENFORCED" || f.kernel.quarantine == "" {
		t.Fatal("the quarantine did not survive a restart")
	}
}

func TestVG06UnconfirmedNarrowBlockBlocksEverything(t *testing.T) {
	f := newStart(t)
	f.bridges.missing = "d1"
	f.kernel.hide = true
	f.start(false)
	if !strings.Contains(f.kernel.quarantine, `iifname "aicbr*"`) {
		t.Fatalf("not every network is blocked:\n%s", f.kernel.quarantine)
	}
	f.kernel.hide = false
	f.start(true)
	if strings.Contains(f.kernel.quarantine, "aicbr*") {
		t.Fatal("the wide block stayed after the narrow one was confirmed")
	}
}

func TestVG06VerifiedRebuildReleasesRuleFaultsOnly(t *testing.T) {
	f := newStart(t)
	ctx := context.Background()
	for _, reason := range []string{"endpoint_unverified", "drift"} {
		if err := f.svc.noteQuarantine(ctx, "n1", 1, reason); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.noteQuarantine(ctx, "n2", 1, "endpoint_unverified"); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE policy_instances SET state = 'REJECTED' WHERE network_id = 'n2'`)
	f.start(true)
	if got := f.reasons(); len(got) != 1 || got["n1/drift"] != "ENFORCED" {
		t.Fatalf("records %v", got)
	}
	res, err := f.db.Queries().GetNetworkResource(ctx, "n2")
	if err != nil || res.Quarantined != 0 {
		t.Fatalf("n2 %+v %v", res, err)
	}
	policy, err := f.db.Queries().GetPolicyInstance(ctx, sqlcgen.GetPolicyInstanceParams{NetworkID: "n2", Generation: 1})
	if err != nil || !verifiedPolicy(policy) {
		t.Fatalf("policy %+v %v", policy, err)
	}
	if res, _ := f.db.Queries().GetNetworkResource(ctx, "n1"); res.Quarantined != 1 {
		t.Fatal("the drifted network was opened")
	}
}

func TestVG06CrashAtEachStepConverges(t *testing.T) {
	for _, point := range []string{"after_quarantine_install", "after_startup_policy", "after_guard_removed"} {
		t.Run(point, func(t *testing.T) {
			f := newStart(t)
			f.bridges.missing = "d1"
			t.Setenv("AIC_FAILPOINT", point)
			if err := f.svc.StartFirewall(context.Background()); !errors.Is(err, journal.ErrCrashed) {
				t.Fatalf("no crash: %v", err)
			}
			if point != "after_guard_removed" && !f.kernel.guard {
				t.Fatal("the guard was removed early")
			}
			_ = os.Unsetenv("AIC_FAILPOINT")
			f.start(true)
			if got := f.reasons(); len(got) != 1 || got["n1/drift"] != "ENFORCED" {
				t.Fatalf("records %v", got)
			}
		})
	}
}

func TestVG06ReturnedGuardRebuildsTheFirewall(t *testing.T) {
	f := newStart(t)
	f.start(true)
	f.kernel.guard = true
	f.svc.checkGuard(context.Background())
	if f.kernel.guard || !f.svc.FirewallReady() {
		t.Fatal("the firewall stayed closed after the guard returned")
	}
	// A failing rebuild is left to the period, so an event cannot spin it.
	f.kernel.guard, f.kernel.refuse = true, "open"
	f.svc.checkGuard(context.Background())
	f.kernel.events = nil
	f.svc.checkGuard(context.Background())
	if len(f.kernel.events) != 0 {
		t.Fatalf("retried on an event: %v", f.kernel.events)
	}
}

func TestVG06StartupWithoutNetworksKeepsTheGuard(t *testing.T) {
	f := newStart(t)
	f.exec(`UPDATE network_attachments SET state = 'DETACHING'`)
	f.exec(`UPDATE network_resources SET state = 'DELETE_REQUESTED'`)
	f.exec(`UPDATE network_resources SET state = 'DELETING'`)
	f.exec(`UPDATE network_resources SET state = 'DELETED'`)
	f.start2()
	if !f.svc.FirewallReady() || !f.kernel.guard {
		t.Fatalf("ready=%v guard=%v", f.svc.FirewallReady(), f.kernel.guard)
	}
}

func TestNETDeletedNetworkLosesItsQuarantine(t *testing.T) {
	f := newStart(t)
	ctx := context.Background()
	f.exec(`UPDATE network_attachments SET state = 'DETACHING'`)
	if err := f.svc.noteQuarantine(ctx, "n2", 1, "drift"); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO subnet_allocations (id, project_id, network_id, start_addr, end_addr, prefix, state, created_at) VALUES ('s2','p','n2',1,2,26,'ALLOCATED','t')`)
	f.bridges.missing = "d2"
	if _, err := f.svc.DeleteNetwork(ctx, "n2", "k"); err != nil {
		t.Fatal(err)
	}
	if got := f.reasons(); len(got) != 0 || f.kernel.quarantine != "" {
		t.Fatalf("a freed subnet stayed blocked: %v\n%s", got, f.kernel.quarantine)
	}
}

func TestNETConcurrentAppliesKeepTheNewestSnapshot(t *testing.T) {
	f := newStart(t)
	ctx := context.Background()
	f.current = true
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sub := 128 + i*64
			_, err := f.db.SQL.Exec(`INSERT INTO network_resources (id, project_id, name, profile, state, generation, quarantined, created_at) VALUES (?, 'p', ?, 'INTERNAL', 'READY', 1, 0, 't')`, "x"+strconv.Itoa(i), "x"+strconv.Itoa(i))
			if err == nil {
				_, err = f.db.SQL.Exec(`INSERT INTO network_instances (id, project_id, network_id, generation, docker_id, subnet, bridge_name, state, operation_id, created_at) VALUES (?, 'p', ?, 1, 'dx', ?, ?, 'READY', 'o', 't')`,
					"xi"+strconv.Itoa(i), "x"+strconv.Itoa(i), "10.210."+strconv.Itoa(sub/256)+"."+strconv.Itoa(sub%256)+"/26", "aicbrx"+strconv.Itoa(i))
			}
			if err == nil {
				err = f.svc.ReapplyPolicy(ctx)
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for i := 0; i < 8; i++ {
		if !strings.Contains(f.kernel.policy, `"aicbrx`+strconv.Itoa(i)+`"`) {
			t.Errorf("an older snapshot replaced network x%d", i)
		}
	}
}
