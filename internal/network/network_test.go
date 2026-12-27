package network

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLabBootFixtureMatchesGuard(t *testing.T) {
	got, err := BootGuard("aic_boot", "aic_boot_br", "filter - 20", "aicbr")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("../../lab/boot.nft")
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatalf("lab/boot.nft does not match BootGuard:\n%s", got)
	}
}

func TestApplyNetworkRejectsUnlisted(t *testing.T) {
	if _, ok := ApplyNetwork(Deleted, EvProvision); ok {
		t.Fatal("deleted network accepted a transition")
	}
	next, ok := ApplyNetwork(Allocating, EvProvision)
	if !ok || next != Provisioning {
		t.Fatalf("allocating -> %s ok=%v", next, ok)
	}
	next, ok = ApplyNetwork(Ready, EvRecover)
	if !ok || next != RecoveryRequired {
		t.Fatalf("ready recover -> %s ok=%v", next, ok)
	}
}

func TestApplyAttachmentAndSubnet(t *testing.T) {
	next, ok := ApplyAttachment(Verifying, EvAttachVerified)
	if !ok || next != Attached {
		t.Fatalf("attachment %s %v", next, ok)
	}
	if _, ok := ApplyAttachment(DetachedVerified, EvAttachDetach); ok {
		t.Fatal("detached attachment accepted detach")
	}
	released, ok := ApplySubnet(SubnetReleasing, EvSubnetReleased)
	if !ok || released != SubnetReleased {
		t.Fatalf("release %s %v", released, ok)
	}
	if _, ok := ApplySubnet(SubnetBlocked, EvSubnetReleased); ok {
		t.Fatal("blocked allocation released without the releasing step")
	}
	auth, ok := ApplyAuthorization(AuthPending, EvAuthVerified)
	if !ok || auth != AuthAuthorized {
		t.Fatalf("authorization %s %v", auth, ok)
	}
	if _, ok := ApplyAuthorization(AuthRevoked, EvAuthVerified); ok {
		t.Fatal("revoked authorization was reused")
	}
	if _, ok := ApplyAuthorization(AuthAttachedPlaceholder(), EvAuthVerified); ok {
		t.Fatal("physical attachment state was treated as authorization")
	}
	q, ok := ApplyQuarantine(QEnforcing, EvQVerified)
	if !ok || q != QEnforced {
		t.Fatalf("quarantine %s %v", q, ok)
	}
	if _, ok := ApplyQuarantine(QEnforced, EvQReleaseVerified); ok {
		t.Fatal("enforced quarantine was released without recovery")
	}
	if _, ok := ApplyQuarantine(QRequested, EvQVerified); ok {
		t.Fatal("requested quarantine was reported enforced")
	}
}

func AuthAttachedPlaceholder() Authorization { return Authorization("ATTACHED") }

func TestFirstFitSkipsDefaultRouteAndOverlaps(t *testing.T) {
	pool, err := ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	def, err := ParseCIDR("0.0.0.0/0")
	if err != nil {
		t.Fatal(err)
	}
	lan, err := ParseCIDR("10.210.0.0/26")
	if err != nil {
		t.Fatal(err)
	}
	got, err := FirstFit(pool, 26, Conflicts([]Interval{def, lan}))
	if err != nil {
		t.Fatal(err)
	}
	text, err := got.Format()
	if err != nil {
		t.Fatal(err)
	}
	if text != "10.210.0.64/26" {
		t.Fatalf("selected %s", text)
	}
	if _, err := FirstFit(pool, 16, nil); err == nil {
		t.Fatal("prefix equal to the pool was accepted")
	}
	total, available, err := Capacity(pool, 26, Conflicts([]Interval{def, lan}))
	if err != nil || total != 1024 || available != 1023 {
		t.Fatalf("capacity total=%d available=%d err=%v", total, available, err)
	}
	for _, cidr := range SpecialUse() {
		if cidr == "0.0.0.0/0" {
			t.Fatal("special-use set included the default route")
		}
	}
}

func TestAliasGrammar(t *testing.T) {
	if _, err := Normalize("API"); err == nil {
		t.Fatal("uppercase accepted")
	}
	if _, err := Normalize("platform-net"); err == nil {
		t.Fatal("platform prefix accepted")
	}
	if _, err := Normalize("gateway"); err == nil {
		t.Fatal("reserved alias accepted")
	}
	got, err := Normalize("api")
	if err != nil || got != "api" {
		t.Fatalf("api: %v %s", err, got)
	}
}

func testHooks() Hooks {
	return Hooks{
		InetTable: "aic_filter", InetChain: "c_fwd", InetPriority: "filter - 10",
		BridgeTable: "aic_guard", BridgeChain: "br_pre", BridgePriority: "dstnat",
	}
}

func TestCompilePeersAndExternalDeny(t *testing.T) {
	snap := PolicySnapshot{
		Hooks: testHooks(), BridgePrefix: "aicbr", Untouchable: []string{"aic_boot", "aic_quarantine"},
		Resolver: "192.168.121.1", ControlIP: "172.19.0.2", ControlPort: 7443,
		Protected: []string{"10.0.0.0/8", "192.168.121.0/24"},
		Managed:   []ManagedNet{{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0123456789", Profile: "INTERNET_ENABLED"}},
		Endpoints: []EndpointIdentity{
			{IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "aicbr0123456789", Profile: "INTERNET_ENABLED", Role: "WORKLOAD"},
			{IfIndex: 11, MAC: "02:00:00:00:00:02", IP: "10.210.0.3", Bridge: "aicbr0123456789", Profile: "INTERNET_ENABLED", Role: "WORKLOAD"},
			{IfIndex: 12, MAC: "02:00:00:00:00:0c", IP: "172.19.0.10", Bridge: "aicbrcontrol000", Profile: "INTERNAL", Role: "CONTROL"},
		},
	}
	text, rules, err := Compile(snap)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := Compile(snap)
	if err != nil || again != text {
		t.Fatal("compiler output changed")
	}
	if strings.Contains(text, "policy drop") || strings.Contains(text, "aic_boot") || strings.Contains(text, "aic_quarantine") || strings.Contains(text, "cgroupv2") {
		t.Fatalf("policy was not scoped:\n%s", text)
	}
	if strings.Contains(text, "flush table") || !strings.Contains(text, "delete table inet") || !strings.Contains(text, "delete table bridge") {
		t.Fatalf("policy did not replace the operational tables:\n%s", text)
	}
	if err := RulesCover(snap, rules); err != nil {
		t.Fatal(err)
	}
	if hasAccept(rules, func(r Rule) bool { return r.L4 == "icmp" || strings.Contains(r.Comment, "icmp") }) {
		t.Fatal("compiler invented an ICMP allow")
	}
	if !hasAccept(rules, func(r Rule) bool {
		return r.Comment == "peer" && r.Saddr == "10.210.0.2" && r.Daddr == "10.210.0.3" && r.Dport == "" && r.Iif == 10
	}) {
		t.Fatal("same-bridge peers did not keep an unrestricted port accept")
	}
	fwd := chainBody(text, "chain c_fwd {")
	if web, prefix := strings.Index(fwd, `comment "web"`), strings.Index(fwd, `comment "boot_prefix"`); web < 0 || prefix < 0 || web > prefix {
		t.Fatalf("https accept is not reachable before the bridge-prefix drop:\n%s", fwd)
	}
	if !strings.Contains(text, `ibrname "aicbr*" ether type ip6 counter drop comment "bridge_v6"`) {
		t.Fatal("ipv6 drop does not match the bridge name")
	}
	bridged := chainBody(text, "chain br_pre_fwd {")
	if peer, terminal := strings.Index(bridged, `comment "peer"`), strings.Index(bridged, `comment "bridge_forward"`); peer < 0 || terminal < 0 || peer > terminal {
		t.Fatalf("same-bridge peer accept is not before the forward drop:\n%s", bridged)
	}
	if arp, terminal := strings.Index(bridged, `arp saddr ip 10.210.0.2`), strings.Index(bridged, `comment "bridge_forward"`); arp < 0 || terminal < 0 || arp > terminal {
		t.Fatalf("verified ARP is not accepted before the forward drop:\n%s", bridged)
	}
	internal := snap
	internal.Managed = []ManagedNet{{Prefix: "10.210.0.64/26", Gateway: "10.210.0.65", Profile: "INTERNAL"}}
	internal.Endpoints = []EndpointIdentity{{IfIndex: 13, MAC: "02:00:00:00:00:0d", IP: "10.210.0.66", Bridge: "aicbrinternal00", Profile: "INTERNAL", Role: "WORKLOAD"}}
	internal.Protected = []string{"10.0.0.0/8"}
	_, internalRules, err := Compile(internal)
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(internal, internalRules); err != nil {
		t.Fatal(err)
	}
	if hasAccept(internalRules, func(r Rule) bool { return r.Dport == "80" || r.Dport == "443" }) {
		t.Fatal("internal network accepted external web")
	}
	if _, _, err := Compile(PolicySnapshot{Hooks: Hooks{InetTable: "fwd"}, BridgePrefix: "aicbr"}); err == nil {
		t.Fatal("keyword-sized incomplete hooks were accepted")
	}
	missing := snap
	missing.Endpoints = []EndpointIdentity{{IfIndex: 0, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "aicbr0123456789", Role: "WORKLOAD"}}
	if _, _, err := Compile(missing); err == nil {
		t.Fatal("an accept was compiled without an interface index")
	}
}

func TestRulesCoverRejectsHandWrittenHole(t *testing.T) {
	snap := PolicySnapshot{
		BridgePrefix: "aicbr", Resolver: "192.168.121.1",
		Protected: []string{"10.0.0.0/8"},
		Managed:   []ManagedNet{{Prefix: "10.210.0.0/26", Profile: "INTERNET_ENABLED"}},
		Endpoints: []EndpointIdentity{{
			IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "br", Profile: "INTERNET_ENABLED", Role: "WORKLOAD",
		}},
	}
	rules := []Rule{
		{IifName: "aicbr*", Verdict: "drop", Comment: "boot_prefix"},
		{Saddr: "10.210.0.2", L4: "tcp", Dport: "22", Verdict: "accept", Comment: "ssh"},
		{Saddr: "10.210.0.2", Daddr: "10.0.0.0/8", Verdict: "drop", Comment: "protected"},
		{Saddr: "10.210.0.0/26", Verdict: "drop", Comment: "managed_terminal"},
	}
	if err := RulesCover(snap, rules); err == nil {
		t.Fatal("an external tcp 22 accept was treated as covered")
	}
	open := []Rule{{Verdict: "accept", Comment: "all"}, {IifName: "aicbr*", Verdict: "drop"}, {Saddr: "10.210.0.0/26", Verdict: "drop"}, {Saddr: "10.210.0.2", Daddr: "10.0.0.0/8", Verdict: "drop"}}
	if err := RulesCover(snap, open); err == nil {
		t.Fatal("an unconditional accept was treated as covered")
	}
}

func TestParseNFTJSONRejectsUnknownAccept(t *testing.T) {
	raw := []byte(`{"nftables":[{"rule":{"comment":"managed_terminal","expr":[{"match":{"left":{"payload":{"protocol":"ip","field":"saddr"}},"right":"10.210.0.0/26"}},{"drop":null}]}},{"rule":{"comment":"mystery","expr":[{"accept":null},{"masquerade":null}]}}]}`)
	if _, err := ParseNFTJSON(raw); err == nil {
		t.Fatal("an unparsed accept was accepted")
	}
	drop := []byte(`{"nftables":[{"rule":{"comment":"boot_prefix","expr":[{"match":{"left":{"meta":{"key":"iifname"}},"right":"aicbr*"}},{"drop":null}]}}]}`)
	rules, err := ParseNFTJSON(drop)
	if err != nil || len(rules) != 1 || rules[0].IifName != "aicbr*" || rules[0].Verdict != "drop" {
		t.Fatalf("parsed %+v %v", rules, err)
	}
	ct := []byte(`{"nftables":[{"rule":{"comment":"reply","expr":[{"match":{"op":"in","left":{"ct":{"key":"state"}},"right":["established","related"]}},{"match":{"left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"10.210.0.2"}},{"accept":null}]}}]}`)
	rules, err = ParseNFTJSON(ct)
	if err != nil || len(rules) != 1 || !rules[0].CT || rules[0].Verdict != "accept" || rules[0].Daddr != "10.210.0.2" {
		t.Fatalf("conntrack accept parsed %+v %v", rules, err)
	}
	prefixed := []byte(`{"nftables":[{"rule":{"comment":"managed_terminal","expr":[{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"saddr"}},"right":{"prefix":{"addr":"10.210.0.0","len":26}}}},{"drop":null}]}}]}`)
	rules, err = ParseNFTJSON(prefixed)
	if err != nil || len(rules) != 1 || rules[0].Saddr != "10.210.0.0/26" || rules[0].Verdict != "drop" {
		t.Fatalf("nft prefix drop parsed %+v %v", rules, err)
	}
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	named := []byte(`{"nftables":[{"rule":{"comment":"peer","expr":[{"match":{"op":"==","left":{"meta":{"key":"iif"}},"right":"lo"}},{"match":{"op":"==","left":{"payload":{"protocol":"ether","field":"saddr"}},"right":"02:00:00:00:00:01"}},{"accept":null}]}}]}`)
	rules, err = ParseNFTJSON(named)
	if err != nil || len(rules) != 1 || rules[0].Iif != lo.Index || rules[0].MAC != "02:00:00:00:00:01" || rules[0].Verdict != "accept" {
		t.Fatalf("named iif accept parsed %+v %v", rules, err)
	}
	missing := []byte(`{"nftables":[{"rule":{"comment":"peer","expr":[{"match":{"op":"==","left":{"meta":{"key":"iif"}},"right":"aic-no-such-if"}},{"accept":null}]}}]}`)
	if _, err := ParseNFTJSON(missing); err == nil {
		t.Fatal("an accept for an unknown interface name was parsed")
	}
	cross := []byte(`{"nftables":[{"rule":{"comment":"bridge_cross","expr":[{"match":{"op":"==","left":{"meta":{"key":"ibrname"}},"right":"aicbrpkt00001"}},{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"daddr"}},"right":{"prefix":{"addr":"10.210.50.64","len":26}}}},{"drop":null}]}}]}`)
	rules, err = ParseNFTJSON(cross)
	if err != nil || len(rules) != 1 || rules[0].IifName != "aicbrpkt00001" || rules[0].Daddr != "10.210.50.64/26" || rules[0].Verdict != "drop" {
		t.Fatalf("bridge cross drop parsed %+v %v", rules, err)
	}
	arpIP := []byte(`{"nftables":[{"rule":{"comment":"arp_endpoint","expr":[{"match":{"op":"==","left":{"payload":{"protocol":"arp","field":"saddr ip"}},"right":"10.210.0.2"}},{"accept":null}]}}]}`)
	rules, err = ParseNFTJSON(arpIP)
	if err != nil || len(rules) != 1 || rules[0].L4 != "arp" || rules[0].Saddr != "10.210.0.2" || rules[0].Verdict != "accept" {
		t.Fatalf("arp sender accept parsed %+v %v", rules, err)
	}
	arp := []byte(`{"nftables":[{"rule":{"comment":"arp_endpoint","expr":[{"match":{"left":{"payload":{"protocol":"ether","field":"type"}},"right":2054}},{"accept":null}]}}]}`)
	rules, err = ParseNFTJSON(arp)
	if err != nil || len(rules) != 1 || rules[0].L4 != "arp" || rules[0].Verdict != "accept" {
		t.Fatalf("arp accept parsed %+v %v", rules, err)
	}
}

func TestCompileDropsTrafficEnteringAnotherManagedBridge(t *testing.T) {
	snap := PolicySnapshot{
		Hooks: testHooks(), BridgePrefix: "aicbr", Untouchable: []string{"aic_boot", "aic_quarantine"},
		Resolver: "192.168.121.1", Protected: []string{"10.0.0.0/8"},
		Managed: []ManagedNet{
			{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0000000001", Profile: "INTERNET_ENABLED"},
			{Prefix: "10.210.0.64/26", Gateway: "10.210.0.65", Bridge: "aicbr0000000002", Profile: "INTERNET_ENABLED"},
		},
		Endpoints: []EndpointIdentity{
			{IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "aicbr0000000001", Profile: "INTERNET_ENABLED", Role: "WORKLOAD"},
			{IfIndex: 20, MAC: "02:00:00:00:00:02", IP: "10.210.0.66", Bridge: "aicbr0000000002", Profile: "INTERNET_ENABLED", Role: "WORKLOAD"},
		},
	}
	text, rules, err := Compile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(snap, rules); err != nil {
		t.Fatal(err)
	}
	pre := chainBody(text, "chain br_pre {")
	if !strings.Contains(pre, `ibrname "aicbr0000000001" ip daddr 10.210.0.64/26 counter drop comment "bridge_cross"`) ||
		!strings.Contains(pre, `ibrname "aicbr0000000002" ip daddr 10.210.0.0/26 counter drop comment "bridge_cross"`) {
		t.Fatalf("bridge prerouting does not drop the other prefix:\n%s", pre)
	}
	if strings.Contains(chainBody(text, "chain c_fwd {"), "bridge_cross") {
		t.Fatal("cross-bridge drop was placed on the inet forward hook")
	}
	if strings.Contains(text, `comment "peer"`) {
		t.Fatal("endpoints on different bridges were given a peer accept")
	}
	neighbor := snap
	neighbor.Managed = []ManagedNet{
		{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0000000001", Profile: "INTERNAL"},
		{Prefix: "10.210.0.64/26", Gateway: "10.210.0.65", Bridge: "aicbr0000000002", Profile: "INTERNET_ENABLED"},
	}
	neighbor.Endpoints = []EndpointIdentity{
		{IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "aicbr0000000001", Profile: "INTERNAL", Role: "WORKLOAD"},
		{IfIndex: 20, MAC: "02:00:00:00:00:02", IP: "10.210.0.66", Bridge: "aicbr0000000002", Profile: "INTERNET_ENABLED", Role: "WORKLOAD"},
	}
	_, neighborRules, err := Compile(neighbor)
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(neighbor, neighborRules); err != nil {
		t.Fatal(err)
	}
	hole := append([]Rule{}, neighborRules...)
	hole = append(hole, Rule{Saddr: "10.210.0.2", L4: "tcp", Dport: "443", Verdict: "accept", Comment: "web"})
	if err := RulesCover(neighbor, hole); err == nil {
		t.Fatal("an internal address was allowed to accept external web")
	}
	missing := rules[:0]
	for _, rule := range rules {
		if rule.Comment == "bridge_cross" {
			continue
		}
		missing = append(missing, rule)
	}
	if err := RulesCover(snap, missing); err == nil {
		t.Fatal("two managed bridges without a cross drop were covered")
	}
}

func chainBody(text, header string) string {
	start := strings.Index(text, header)
	if start < 0 {
		return ""
	}
	rest := text[start+len(header):]
	end := strings.Index(rest, "\n  chain ")
	if end < 0 {
		end = strings.Index(rest, "\n}")
	}
	if end < 0 {
		return rest
	}
	return rest[:end]
}

func hasAccept(rules []Rule, pred func(Rule) bool) bool {
	for _, rule := range rules {
		if rule.Verdict == "accept" && pred(rule) {
			return true
		}
	}
	return false
}

func TestProbeContract(t *testing.T) {
	cfg := ProbeConfig{
		Interval: time.Second, Timeout: time.Second, SuccessThreshold: 2, FailureThreshold: 3,
		Freshness: 2 * time.Second, Concurrency: 1, BodyLimit: 32, Identity: "cgroupv2", Cgroup: "/aic.slice/aic-probe.service",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (ProbeConfig{Interval: time.Second, Timeout: time.Second, SuccessThreshold: 2, FailureThreshold: 3, Freshness: time.Second, Concurrency: 1, BodyLimit: 32, Identity: "cgroupv2", Cgroup: "aic-probe"}).Validate(); err == nil {
		t.Fatal("relative cgroup path was accepted")
	}
	stopped := Advance(Health{State: ObsStopped, Sequence: 3}, ProbeSuccess, 2, 3)
	if stopped.State != ObsStopped || stopped.Sequence != 3 {
		t.Fatalf("STOPPED changed to %+v", stopped)
	}
	h := Advance(Health{State: ObsUnknown}, ProbeSuccess, 2, 3)
	if h.State != ObsUnknown || h.Success != 1 {
		t.Fatalf("one success became %s", h.State)
	}
	h = Advance(h, ProbeSuccess, 2, 3)
	if h.State != ObsReady {
		t.Fatalf("threshold success stayed %s", h.State)
	}
	h = Advance(h, ProbeFailed, 2, 3)
	if h.State != ObsReady || h.Failure != 1 || h.Success != 0 {
		t.Fatalf("one failure changed %s streaks %d %d", h.State, h.Success, h.Failure)
	}
	lost := Advance(h, ProbeInconclusive, 2, 3)
	if lost.State != ObsUnknown || lost.Success != 0 || lost.Failure != 0 {
		t.Fatalf("inconclusive stayed %+v", lost)
	}
	stale := Expire(Health{State: ObsReady, Sequence: 4}, 3*time.Second, 2*time.Second)
	if stale.State != ObsUnknown || stale.Sequence == 4 {
		t.Fatalf("stale observation stayed %+v", stale)
	}
	if CgroupMatch("0::/system.slice/aic-probe-evil.service", "/aic.slice/aic-probe.service") {
		t.Fatal("cgroup substring matched")
	}
	if !CgroupMatch("0::/aic.slice/aic-probe.service", "/aic.slice/aic-probe.service") {
		t.Fatal("exact cgroup path did not match")
	}
	if ProbeAllowed("0::/aic.slice/aic-probe.service", "/aic.slice/aic-probe.service", "tcp dport 80 accept") {
		t.Fatal("probe dialed without a cgroupv2 rule")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example", http.StatusFound)
	}))
	defer srv.Close()
	host, port := splitHost(t, srv.URL)
	if err := HTTPReady(t.Context(), host, port, "/", 32, 200); err == nil {
		t.Fatal("redirect was followed")
	}
	if err := HTTPReady(t.Context(), "example.com", 80, "/", 32, 200); err == nil {
		t.Fatal("name was resolved")
	}
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ready-body-that-is-longer-than-the-limit"))
	}))
	defer okSrv.Close()
	host, port = splitHost(t, okSrv.URL)
	if err := HTTPReady(t.Context(), host, port, "/", 8, 200); err != nil {
		t.Fatal(err)
	}
}

func splitHost(t *testing.T, raw string) (string, int) {
	t.Helper()
	u, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	host, portText, err := net.SplitHostPort(u.URL.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func TestFR82GatewayGrantAndTerminalDrop(t *testing.T) {
	snap := PolicySnapshot{
		Hooks: testHooks(), BridgePrefix: "aicbr", Untouchable: []string{"aic_boot", "aic_quarantine"},
		Resolver: "192.168.121.1", Protected: []string{"10.0.0.0/8"},
		Managed: []ManagedNet{{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0123456789", Profile: "INTERNAL"}},
		Endpoints: []EndpointIdentity{{
			IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "aicbr0123456789", Profile: "INTERNAL", Role: "WORKLOAD",
		}},
		GatewayUID: 1001, GatewayPorts: []int{20000},
		GatewayGrants: []GatewayGrant{{
			Bridge: "aicbr0123456789", IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Port: 3000,
		}},
		BridgeOutputIdentity: true,
	}
	text, rules, err := Compile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(snap, rules); err != nil {
		t.Fatal(err)
	}
	out := chainBody(text, "chain c_fwd_out {")
	if grant, terminal := strings.Index(out, `comment "gw_grant"`), strings.Index(out, `comment "gw_terminal"`); grant < 0 || terminal < 0 || grant > terminal {
		t.Fatalf("gateway grant is not before the terminal drop:\n%s", out)
	}
	if !strings.Contains(out, "meta skuid 1001") || !strings.Contains(out, `oifname "aicbr0123456789"`) {
		t.Fatalf("gateway output grant is missing identity:\n%s", out)
	}
	in := chainBody(text, "chain c_fwd_in {")
	if reply, boot := strings.Index(in, `comment "gw_reply"`), strings.Index(in, `comment "boot_in"`); reply < 0 || boot < 0 || reply > boot {
		t.Fatalf("gateway reply is not before the bridge input drop:\n%s", in)
	}
	if !strings.Contains(text, `chain br_pre_out {`) || !strings.Contains(text, `comment "gw_ident"`) {
		t.Fatalf("bridge output identity rule is missing:\n%s", text)
	}
	if strings.Contains(chainBody(text, "chain c_fwd {"), `comment "gw_`) {
		t.Fatal("a gateway rule was placed on the forward chain")
	}
	without := snap
	without.GatewayGrants = nil
	_, revoked, err := Compile(without)
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(without, revoked); err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(without, rules); err == nil {
		t.Fatal("a revoked grant still covered the snapshot")
	}
	if _, _, err := Compile(PolicySnapshot{Hooks: testHooks(), BridgePrefix: "aicbr", GatewayGrants: snap.GatewayGrants}); err == nil {
		t.Fatal("a gateway grant compiled without a gateway user id")
	}
}

func TestFR87ParseGatewayMatches(t *testing.T) {
	grant := []byte(`{"nftables":[{"rule":{"comment":"gw_grant","expr":[{"match":{"left":{"meta":{"key":"skuid"}},"right":1001}},{"match":{"left":{"meta":{"key":"oifname"}},"right":"aicbr0123456789"}},{"match":{"left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"10.210.0.2"}},{"match":{"left":{"payload":{"protocol":"tcp","field":"dport"}},"right":3000}},{"accept":null}]}}]}`)
	rules, err := ParseNFTJSON(grant)
	if err != nil || len(rules) != 1 || rules[0].Skuid != 1001 || rules[0].OifName != "aicbr0123456789" || rules[0].Daddr != "10.210.0.2" || rules[0].Dport != "3000" {
		t.Fatalf("gateway grant parsed %+v %v", rules, err)
	}
	ident := []byte(`{"nftables":[{"rule":{"comment":"gw_ident","expr":[{"match":{"left":{"meta":{"key":"oif"}},"right":10}},{"match":{"left":{"payload":{"protocol":"ether","field":"daddr"}},"right":"02:00:00:00:00:01"}},{"match":{"left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"10.210.0.2"}},{"accept":null}]}}]}`)
	rules, err = ParseNFTJSON(ident)
	if err != nil || len(rules) != 1 || rules[0].Oif != 10 || rules[0].DstMAC != "02:00:00:00:00:01" || rules[0].Daddr != "10.210.0.2" {
		t.Fatalf("gateway identity parsed %+v %v", rules, err)
	}
	unknown := []byte(`{"nftables":[{"rule":{"comment":"gw_grant","expr":[{"match":{"left":{"meta":{"key":"mark"}},"right":1}},{"accept":null}]}}]}`)
	if _, err := ParseNFTJSON(unknown); err == nil {
		t.Fatal("an unparsed gateway accept was accepted")
	}
}

func TestDriftAndPeriod(t *testing.T) {
	desired := BridgeView{DockerID: "a", Subnet: "10.210.0.0/26", ProjectID: "p", ResourceID: "n", Generation: "1", Present: true}
	if !Drifted(desired, BridgeView{Present: false}) {
		t.Fatal("missing bridge was not drift")
	}
	if Drifted(desired, desired) {
		t.Fatal("matching bridge was drift")
	}
	now := time.Unix(100, 0)
	if !Due(now, now.Add(time.Millisecond), 30*time.Second, true) {
		t.Fatal("a security hint waited for the reconcile period")
	}
	if Due(now, now.Add(time.Second), 30*time.Second, false) {
		t.Fatal("the operator period was shortened without a hint")
	}
}

func TestFR90ApprovedResolverRefusesLoopbackUnspecifiedAndMulticast(t *testing.T) {
	if err := validApprovedResolver("192.168.121.1"); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"127.0.0.1", "::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1"} {
		if err := validApprovedResolver(addr); err == nil {
			t.Fatalf("%s was accepted", addr)
		}
	}
}

func probeSnap() PolicySnapshot {
	return PolicySnapshot{
		Hooks: testHooks(), BridgePrefix: "aicbr", Untouchable: []string{"aic_boot", "aic_quarantine"},
		Resolver: "192.168.121.1", ControlIP: "172.19.0.2", ControlPort: 7443,
		Protected: []string{"10.0.0.0/8"},
		Managed:   []ManagedNet{{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0123456789", Profile: "INTERNAL"}},
		Endpoints: []EndpointIdentity{
			{IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Bridge: "aicbr0123456789", Profile: "INTERNAL", Role: "WORKLOAD"},
			{IfIndex: 11, MAC: "02:00:00:00:00:02", IP: "10.210.0.3", Bridge: "aicbr0123456789", Profile: "INTERNAL", Role: "WORKLOAD"},
		},
		ProbePath: "/platform.slice/platform-control.slice/aicd.service", ProbeLevel: 3,
		ProbeTargets: []ProbeTarget{{IP: "10.210.0.2", Port: 8080}, {IP: "10.210.0.3", Port: 8081}},
	}
}

func TestVG03NoProbeLevelEmitsNoProbeAccept(t *testing.T) {
	snap := probeSnap()
	snap.ProbeLevel = 0
	text, rules, err := Compile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "cgroupv2") || strings.Contains(text, "probe_terminal") || hasAccept(rules, func(r Rule) bool {
		return r.Comment == "probe" || r.Comment == "probe_reply" || r.Comment == "probe_terminal"
	}) {
		t.Fatalf("probe accept without a level:\n%s", text)
	}
}

func TestVG03TwoVerifiedServicesEmitTwoProbeAcceptsAndReplies(t *testing.T) {
	text, rules, err := Compile(probeSnap())
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(probeSnap(), rules); err != nil {
		t.Fatal(err)
	}
	nProbe, nReply, nDrop := 0, 0, 0
	for _, rule := range rules {
		if rule.Comment == "probe" {
			nProbe++
		}
		if rule.Comment == "probe_reply" {
			nReply++
		}
		if rule.Comment == "probe_terminal" {
			nDrop++
		}
	}
	if nProbe != 2 || nReply != 2 || nDrop != 2 {
		t.Fatalf("probe %d reply %d drop %d\n%s", nProbe, nReply, nDrop, text)
	}
	if !strings.Contains(text, `ip daddr 10.210.0.2 tcp dport 8080 counter drop comment "probe_terminal"`) {
		t.Fatalf("missing first probe terminal drop:\n%s", text)
	}
	if !strings.Contains(text, `ip daddr 10.210.0.3 tcp dport 8081 counter drop comment "probe_terminal"`) {
		t.Fatalf("missing second probe terminal drop:\n%s", text)
	}
	if !strings.Contains(text, `socket cgroupv2 level 3 "/platform.slice/platform-control.slice/aicd.service" ip daddr 10.210.0.2 tcp dport 8080`) {
		t.Fatalf("missing first probe accept:\n%s", text)
	}
	if !strings.Contains(text, `socket cgroupv2 level 3 "/platform.slice/platform-control.slice/aicd.service" ip daddr 10.210.0.3 tcp dport 8081`) {
		t.Fatalf("missing second probe accept:\n%s", text)
	}
}

func TestVG03RulesCoverRejectsMissingProbeTerminal(t *testing.T) {
	_, rules, err := Compile(probeSnap())
	if err != nil {
		t.Fatal(err)
	}
	kept := rules[:0]
	for _, rule := range rules {
		if rule.Comment != "probe_terminal" {
			kept = append(kept, rule)
		}
	}
	if err := RulesCover(probeSnap(), kept); err == nil {
		t.Fatal("a missing probe terminal drop was accepted")
	}
}

func TestFR79GatewayGrantStaysBeforeProbeTerminal(t *testing.T) {
	snap := probeSnap()
	snap.GatewayUID = 1001
	snap.GatewayPorts = []int{20000}
	snap.GatewayGrants = []GatewayGrant{{
		Bridge: "aicbr0123456789", IfIndex: 10, MAC: "02:00:00:00:00:01", IP: "10.210.0.2", Port: 8080,
	}}
	text, rules, err := Compile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := RulesCover(snap, rules); err != nil {
		t.Fatal(err)
	}
	out := chainBody(text, "chain c_fwd_out {")
	grant, drop := strings.Index(out, `comment "gw_grant"`), strings.Index(out, `comment "probe_terminal"`)
	if grant < 0 || drop < 0 || grant > drop {
		t.Fatalf("gateway grant is not before the probe terminal drop:\n%s", out)
	}
}

func TestVG03MissingProbeLevelStillCompiles(t *testing.T) {
	snap := probeSnap()
	snap.ProbeLevel = 0
	snap.ProbePath = ""
	snap.ProbeTargets = nil
	if _, _, err := Compile(snap); err != nil {
		t.Fatal(err)
	}
}

func TestFR79StaleReadyObservationBecomesUnknown(t *testing.T) {
	stale := Expire(Health{State: ObsReady, Sequence: 4}, 3*time.Second, 2*time.Second)
	if stale.State != ObsUnknown || stale.Sequence == 4 {
		t.Fatalf("stale observation stayed %+v", stale)
	}
}

func TestFR79ProbeAllowedStaysFalseWithoutTheRule(t *testing.T) {
	if ProbeAllowed("0::/aic.slice/aic-probe.service", "/aic.slice/aic-probe.service", "tcp dport 80 accept") {
		t.Fatal("probe dialed without a cgroupv2 rule")
	}
}

func TestFR79NegativeProbeLevelIsRefused(t *testing.T) {
	cfg := ProbeConfig{
		Interval: time.Second, Timeout: time.Second, SuccessThreshold: 2, FailureThreshold: 3,
		Freshness: 2 * time.Second, Concurrency: 1, BodyLimit: 32, Identity: "cgroupv2",
		Cgroup: "/aic.slice/aic-probe.service", Level: -1,
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative probe level was accepted")
	}
}
