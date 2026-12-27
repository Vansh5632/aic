package network

import (
	"strings"
	"testing"
	"time"
)

func samplePolicy(t *testing.T) string {
	t.Helper()
	text, _, err := Compile(PolicySnapshot{
		Hooks:        Hooks{InetTable: "aic_filter", InetChain: "c_fwd", InetPriority: "filter - 10", BridgeTable: "aic_guard", BridgeChain: "br_pre", BridgePriority: "dstnat"},
		BridgePrefix: "aicbr", Resolver: "192.168.121.1",
		Managed:   []ManagedNet{{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0000000001", Profile: "INTERNAL"}},
		Protected: SpecialUse(),
		Endpoints: []EndpointIdentity{{IfIndex: 41, MAC: "02:42:0a:d2:00:02", IP: "10.210.0.2", Bridge: "aicbr0000000001", Profile: "INTERNAL", Role: "WORKLOAD"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestVG06DigestIgnoresCountersAndHandles(t *testing.T) {
	body := samplePolicy(t)
	listing, err := ListingFromText(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := ListingExact(body, listing); err != nil {
		t.Fatal(err)
	}
	first, err := RulesDigest(listing)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.ReplaceAll(string(listing), `"comment"`, `"handle":99,"comment"`)
	second, err := RulesDigest([]byte(changed))
	if err != nil || first != second {
		t.Fatalf("a handle changed the digest: %v", err)
	}
}

func TestVG06ExactCheckSeesAnAddedOrChangedRule(t *testing.T) {
	body := samplePolicy(t)
	listing, err := ListingFromText(body)
	if err != nil {
		t.Fatal(err)
	}
	added := strings.Replace(string(listing), `"nftables":[`, `"nftables":[{"rule":{"family":"inet","table":"aic_filter","chain":"c_fwd","comment":"extra","expr":[{"accept":null}]}},`, 1)
	if ListingExact(body, []byte(added)) == nil {
		t.Fatal("an added accept matched")
	}
	removed := strings.Replace(string(listing), `"comment":"managed_terminal"`, `"comment":"gone"`, 1)
	if ListingExact(body, []byte(removed)) == nil {
		t.Fatal("a replaced rule matched")
	}
	priority := strings.Replace(string(listing), `"prio":-10`, `"prio":-9`, 1)
	if ListingExact(body, []byte(priority)) == nil {
		t.Fatal("a changed chain priority matched")
	}
}

func TestVG06BridgePriorityUsesTheBridgeBase(t *testing.T) {
	n, err := PriorityNumber("bridge", "filter - 20")
	if err != nil || n != -220 {
		t.Fatalf("bridge filter - 20 = %d %v", n, err)
	}
	n, err = PriorityNumber("inet", "filter - 20")
	if err != nil || n != -20 {
		t.Fatalf("inet filter - 20 = %d %v", n, err)
	}
	n, err = PriorityNumber("bridge", "dstnat")
	if err != nil || n != -300 {
		t.Fatalf("bridge dstnat = %d %v", n, err)
	}
}

func TestVG03ParseAndExactListingAcceptTheProbeRule(t *testing.T) {
	text, _, err := Compile(PolicySnapshot{
		Hooks:        Hooks{InetTable: "aic_filter", InetChain: "c_fwd", InetPriority: "filter - 10", BridgeTable: "aic_guard", BridgeChain: "br_pre", BridgePriority: "dstnat"},
		BridgePrefix: "aicbr", Resolver: "192.168.121.1",
		Managed:      []ManagedNet{{Prefix: "10.210.0.0/26", Gateway: "10.210.0.1", Bridge: "aicbr0000000001", Profile: "INTERNAL"}},
		Protected:    SpecialUse(),
		Endpoints:    []EndpointIdentity{{IfIndex: 41, MAC: "02:42:0a:d2:00:02", IP: "10.210.0.2", Bridge: "aicbr0000000001", Profile: "INTERNAL", Role: "WORKLOAD"}},
		ProbePath:    "/platform.slice/platform-control.slice/aicd.service",
		ProbeLevel:   3,
		ProbeTargets: []ProbeTarget{{IP: "10.210.0.2", Port: 8080}},
	})
	if err != nil {
		t.Fatal(err)
	}
	listing, err := ListingFromText(text)
	if err != nil {
		t.Fatal(err)
	}
	if err := ListingExact(text, listing); err != nil {
		t.Fatal(err)
	}
	rules, err := ParseNFTJSON(listing)
	if err != nil {
		t.Fatal(err)
	}
	found, dropped := false, false
	for _, rule := range rules {
		if rule.Comment == "probe" && rule.Daddr == "10.210.0.2" && rule.Dport == "8080" && rule.Iif == 3 {
			found = true
		}
		if rule.Comment == "probe_terminal" && rule.Verdict == "drop" && rule.Daddr == "10.210.0.2" && rule.Dport == "8080" {
			dropped = true
		}
	}
	if !found {
		t.Fatalf("probe rule was not parsed: %+v", rules)
	}
	if !dropped {
		t.Fatalf("probe terminal drop was not parsed: %+v", rules)
	}
}

func TestVG03UnparsedCgroupv2AcceptIsRejected(t *testing.T) {
	raw := []byte(`{"nftables":[{"rule":{"comment":"probe","expr":[{"match":{"left":{"socket":{"key":"cgroupv2","level":3}}},{"accept":null}]}}]}`)
	if _, err := ParseNFTJSON(raw); err == nil {
		t.Fatal("an unparsed cgroupv2 accept was accepted")
	}
}

func TestVG03LiveCgroupv2JSONOmitsLevelAndSlash(t *testing.T) {
	raw := []byte(`{"nftables":[{"rule":{"comment":"probe","expr":[{"match":{"left":{"socket":{"key":"cgroupv2"}},"right":"platform.slice/platform-control.slice/aicd.service"}},{"match":{"left":{"payload":{"protocol":"ip","field":"daddr"}},"right":"10.210.0.2"}},{"match":{"left":{"payload":{"protocol":"tcp","field":"dport"}},"right":8080}},{"accept":null}]}}]}`)
	rules, err := ParseNFTJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].IifName != "/platform.slice/platform-control.slice/aicd.service" || rules[0].Dport != "8080" {
		t.Fatalf("live probe rule parsed as %+v", rules)
	}
}

func TestVG06DriftSettingsMustMeetTheLimits(t *testing.T) {
	ok := DriftConfig{Interval: 3 * time.Second, Timeout: 3 * time.Second, Stale: 10 * time.Second}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []DriftConfig{
		{},
		{Interval: 8 * time.Second, Timeout: 3 * time.Second, Stale: 10 * time.Second},
		{Interval: 3 * time.Second, Timeout: 3 * time.Second, Stale: 11 * time.Second},
		{Interval: 3 * time.Second, Timeout: 7 * time.Second, Stale: 10 * time.Second},
	} {
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%+v was accepted", cfg)
		}
	}
}
