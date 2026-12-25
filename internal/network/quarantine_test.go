package network

import (
	"strings"
	"testing"
)

func TestVG06GuardsMatchTheBridgeNotThePort(t *testing.T) {
	boot, err := BootGuard("aic_boot", "aic_boot_br", "filter - 20", "aicbr")
	if err != nil {
		t.Fatal(err)
	}
	quarantine, err := QuarantineGuard("aic_q", "aic_q_br", "filter - 30", "aicbr", QuarantineScope{All: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{boot, quarantine} {
		_, bridge, _ := strings.Cut(body, "prerouting")
		if !strings.Contains(bridge, `ibrname "aicbr*" counter drop`) || strings.Contains(bridge, "iifname") {
			t.Fatalf("a frame between two containers is not matched:\n%s", body)
		}
		if strings.Contains(body, "policy drop") {
			t.Fatal("host-wide policy drop")
		}
	}
}

func TestVG06QuarantineCoversNeedsEveryDrop(t *testing.T) {
	scope := QuarantineScope{Targets: []QuarantineTarget{{Bridge: "aicbr01", Subnet: "10.210.0.0/26"}}}
	var rules []Rule
	for _, chain := range quarantineChains("aicbr", scope) {
		rules = append(rules, chain.rules...)
	}
	if err := QuarantineCovers("aicbr", scope, rules); err != nil {
		t.Fatal(err)
	}
	for i := range rules {
		less := append(append([]Rule{}, rules[:i]...), rules[i+1:]...)
		if QuarantineCovers("aicbr", scope, less) == nil {
			t.Fatalf("missing drop %+v was accepted", rules[i])
		}
	}
}

func TestVG06QuarantineRejectsAForeignName(t *testing.T) {
	for _, target := range []QuarantineTarget{{Bridge: "docker0"}, {Bridge: `aicbr" accept`}, {Bridge: "aicbr01", Subnet: "x"}} {
		if _, err := QuarantineGuard("q", "qb", "filter - 30", "aicbr", QuarantineScope{Targets: []QuarantineTarget{target}}); err == nil {
			t.Fatalf("%+v was accepted", target)
		}
	}
}
