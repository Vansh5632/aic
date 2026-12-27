package network

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Hooks is the operator-supplied nft placement. Empty fields are rejected.
// Nothing here is a compiled default.
type Hooks struct {
	InetTable      string
	InetChain      string
	InetPriority   string
	BridgeTable    string
	BridgeChain    string
	BridgePriority string
}

// ManagedNet is one bridge the operational policy must deny by default.
type ManagedNet struct {
	Prefix  string
	Gateway string
	Bridge  string
	Profile string
}

// EndpointIdentity is one verified attachment. An accept is emitted only when
// the interface index, MAC, and IPv4 are all present.
type EndpointIdentity struct {
	IfIndex int
	MAC     string
	IP      string
	Bridge  string
	Profile string
	Role    string
}

// ProbeTarget is one verified endpoint address and port that has a probe.
type ProbeTarget struct {
	IP   string
	Port int
}

// GatewayGrant is one broker-authorized destination for the gateway user.
type GatewayGrant struct {
	Bridge  string
	IfIndex int
	MAC     string
	IP      string
	Port    int
}

// PolicySnapshot is one deterministic ruleset input.
type PolicySnapshot struct {
	Hooks                Hooks
	BridgePrefix         string
	Untouchable          []string
	Managed              []ManagedNet
	Protected            []string
	Endpoints            []EndpointIdentity
	Resolver             string
	ControlIP            string
	ControlPort          int
	ProbePath            string
	ProbeLevel           int
	ProbeTargets         []ProbeTarget
	GatewayUID           uint32
	GatewayPorts         []int
	GatewayGrants        []GatewayGrant
	BridgeOutputIdentity bool
}

// Rule is one compiled or observed firewall rule. Tests and the kernel
// parser both produce this shape. The compiler is not the oracle for a
// handwritten rule list.
type Rule struct {
	Saddr   string
	Daddr   string
	Iif     int
	IifName string
	Oif     int
	OifName string
	MAC     string
	DstMAC  string
	Skuid   uint32
	L4      string
	Dport   string
	Sport   string
	CT      bool
	Verdict string
	Comment string
}

// Compile renders operational nft text and the rules that text contains.
// It flushes only the operational tables named in Hooks. Untouchable names
// are boot and quarantine tables and must not appear.
func Compile(snap PolicySnapshot) (string, []Rule, error) {
	if err := validateHooks(snap.Hooks); err != nil {
		return "", nil, err
	}
	if err := ValidBridgePrefix(snap.BridgePrefix); err != nil {
		return "", nil, err
	}
	for _, name := range snap.Untouchable {
		if name == snap.Hooks.InetTable || name == snap.Hooks.BridgeTable {
			return "", nil, fmt.Errorf("operational table %q is also an untouchable guard table", name)
		}
	}
	rules, err := compileRules(snap)
	if err != nil {
		return "", nil, err
	}
	text := renderOperational(snap.Hooks, snap.BridgePrefix, rules)
	for _, name := range snap.Untouchable {
		if strings.Contains(text, name) {
			return "", nil, fmt.Errorf("operational policy names untouchable table %s", name)
		}
	}
	if strings.Contains(text, "policy drop") {
		return "", nil, fmt.Errorf("operational policy uses a host-wide policy drop")
	}
	return text, rules, nil
}

func compileRules(snap PolicySnapshot) ([]Rule, error) {
	for _, ep := range snap.Endpoints {
		if ep.IfIndex <= 0 || ep.MAC == "" || ep.IP == "" || ep.Bridge == "" {
			return nil, fmt.Errorf("endpoint %s has no interface index, MAC, address, or bridge", ep.IP)
		}
		if ep.Role != "WORKLOAD" && ep.Role != "CONTROL" {
			return nil, fmt.Errorf("endpoint %s role %q is not WORKLOAD or CONTROL", ep.IP, ep.Role)
		}
	}
	protected := append([]string(nil), snap.Protected...)
	sort.Strings(protected)
	managed := append([]ManagedNet(nil), snap.Managed...)
	sort.Slice(managed, func(i, j int) bool { return managed[i].Prefix < managed[j].Prefix })
	endpoints := append([]EndpointIdentity(nil), snap.Endpoints...)
	sort.Slice(endpoints, func(i, j int) bool { return endpoints[i].IP < endpoints[j].IP })

	var rules []Rule
	rules = append(rules, Rule{IifName: snap.BridgePrefix + "*", L4: "ip6", Verdict: "drop", Comment: "bridge_v6"})

	for _, src := range endpoints {
		if src.Role != "WORKLOAD" {
			continue
		}
		for _, dst := range endpoints {
			if dst.Role != "WORKLOAD" || dst.Bridge != src.Bridge || dst.IP == src.IP {
				continue
			}
			rules = append(rules, Rule{
				Saddr: src.IP, Daddr: dst.IP, Iif: src.IfIndex, MAC: src.MAC,
				Verdict: "accept", Comment: "peer",
			})
		}
		if src.Profile == "INTERNET_ENABLED" {
			if snap.Resolver == "" {
				return nil, fmt.Errorf("internet-enabled policy requires the approved resolver")
			}
			rules = append(rules, Rule{Saddr: src.IP, Daddr: snap.Resolver, L4: "udp", Dport: "53", Verdict: "accept", Comment: "dns"})
			rules = append(rules, Rule{Saddr: src.IP, Daddr: snap.Resolver, L4: "tcp", Dport: "53", Verdict: "accept", Comment: "dns"})
		}
		for _, dst := range protected {
			if dst == "" {
				continue
			}
			rules = append(rules, Rule{Saddr: src.IP, Daddr: dst, Verdict: "drop", Comment: "protected"})
		}
		if src.Profile == "INTERNET_ENABLED" {
			rules = append(rules, Rule{Saddr: src.IP, L4: "tcp", Dport: "80", Verdict: "accept", Comment: "web"})
			rules = append(rules, Rule{Saddr: src.IP, L4: "tcp", Dport: "443", Verdict: "accept", Comment: "web"})
			rules = append(rules, Rule{Saddr: src.IP, L4: "tcp", Dport: "22", Verdict: "drop", Comment: "denied_tcp"})
			rules = append(rules, Rule{Saddr: src.IP, L4: "tcp", Dport: "25", Verdict: "drop", Comment: "denied_tcp"})
			rules = append(rules, Rule{Saddr: src.IP, L4: "udp", Dport: "443", Verdict: "drop", Comment: "denied_udp"})
			rules = append(rules, Rule{Saddr: snap.Resolver, Daddr: src.IP, L4: "udp", Sport: "53", CT: true, Verdict: "accept", Comment: "dns_reply"})
			for _, dst := range protected {
				rules = append(rules, Rule{Saddr: dst, Daddr: src.IP, Verdict: "drop", Comment: "protected_source"})
			}
			rules = append(rules, Rule{Daddr: src.IP, L4: "tcp", Sport: "80", CT: true, Verdict: "accept", Comment: "reply"})
			rules = append(rules, Rule{Daddr: src.IP, L4: "tcp", Sport: "443", CT: true, Verdict: "accept", Comment: "reply"})
		}
		if src.Role == "WORKLOAD" {
			rules = append(rules, Rule{Iif: src.IfIndex, Saddr: src.IP, MAC: src.MAC, L4: "arp", Verdict: "accept", Comment: "arp_endpoint"})
			rules = append(rules, Rule{Iif: src.IfIndex, L4: "arp", Verdict: "drop", Comment: "arp_spoof"})
		}
	}
	for _, src := range endpoints {
		if src.Role != "CONTROL" {
			continue
		}
		if snap.ControlIP == "" || snap.ControlPort <= 0 {
			return nil, fmt.Errorf("control endpoint requires the broker address and port")
		}
		rules = append(rules, Rule{
			Saddr: src.IP, Daddr: snap.ControlIP, Iif: src.IfIndex, MAC: src.MAC,
			L4: "tcp", Dport: fmt.Sprintf("%d", snap.ControlPort), Verdict: "accept", Comment: "control",
		})
		rules = append(rules, Rule{Saddr: src.IP, Verdict: "drop", Comment: "control_terminal"})
	}
	// A routed packet to another managed bridge is dropped in bridge prerouting.
	// The inet forward hook does not see it: Docker's raw table drops a packet
	// addressed to a container before that hook, and the frame is already on
	// the source bridge. Same-bridge destinations are a different prefix, so
	// they stay on the bridge forward chain.
	for _, src := range managed {
		for _, dst := range managed {
			if src.Bridge == "" || dst.Bridge == "" || src.Bridge == dst.Bridge || src.Prefix == dst.Prefix {
				continue
			}
			rules = append(rules, Rule{
				IifName: src.Bridge, Daddr: dst.Prefix, Verdict: "drop", Comment: "bridge_cross",
			})
		}
	}
	// The prefix drop stays in the ruleset. It follows the identity accepts so
	// an approved peer, DNS, or web flow is reachable, and every other frame
	// from a managed bridge still hits it.
	rules = append(rules, Rule{IifName: snap.BridgePrefix + "*", Verdict: "drop", Comment: "boot_prefix"})
	for _, net := range managed {
		for _, dst := range protected {
			rules = append(rules, Rule{Saddr: net.Prefix, Daddr: dst, Verdict: "drop", Comment: "protected"})
		}
		if net.Gateway != "" {
			rules = append(rules, Rule{Saddr: net.Gateway, L4: "arp", Verdict: "accept", Comment: "arp_gateway"})
		}
		rules = append(rules, Rule{Saddr: net.Prefix, Verdict: "drop", Comment: "managed_terminal"})
		rules = append(rules, Rule{Daddr: net.Prefix, Verdict: "drop", Comment: "inbound"})
	}
	if snap.ProbeLevel > 0 && snap.ProbePath != "" {
		if !strings.HasPrefix(snap.ProbePath, "/") {
			return nil, fmt.Errorf("probe cgroup path must be absolute")
		}
		targets := append([]ProbeTarget(nil), snap.ProbeTargets...)
		sort.Slice(targets, func(i, j int) bool {
			if targets[i].IP != targets[j].IP {
				return targets[i].IP < targets[j].IP
			}
			return targets[i].Port < targets[j].Port
		})
		seen := map[string]bool{}
		for _, target := range targets {
			if target.IP == "" || target.Port <= 0 || target.Port > 65535 {
				return nil, fmt.Errorf("probe target is missing an address or port")
			}
			port := fmt.Sprintf("%d", target.Port)
			key := target.IP + "|" + port
			if seen[key] {
				continue
			}
			seen[key] = true
			rules = append(rules, Rule{
				Daddr: target.IP, L4: "tcp", Dport: port,
				IifName: snap.ProbePath, Iif: snap.ProbeLevel, Verdict: "accept", Comment: "probe",
			})
			rules = append(rules, Rule{
				Saddr: target.IP, L4: "tcp", Sport: port, CT: true, Verdict: "accept", Comment: "probe_reply",
			})
			rules = append(rules, Rule{
				Daddr: target.IP, L4: "tcp", Dport: port, Verdict: "drop", Comment: "probe_terminal",
			})
		}
	}
	gwRules, err := compileGateway(snap)
	if err != nil {
		return nil, err
	}
	rules = append(rules, gwRules...)
	return rules, nil
}

func compileGateway(snap PolicySnapshot) ([]Rule, error) {
	if snap.GatewayUID == 0 {
		if len(snap.GatewayGrants) > 0 || len(snap.GatewayPorts) > 0 {
			return nil, fmt.Errorf("gateway grants require a gateway user id")
		}
		return nil, nil
	}
	var rules []Rule
	rules = append(rules, Rule{
		Skuid: snap.GatewayUID, OifName: "lo", Saddr: "127.0.0.1", Daddr: "127.0.0.1",
		L4: "tcp", CT: true, Verdict: "accept", Comment: "gw_loop",
	})
	ports := append([]int(nil), snap.GatewayPorts...)
	sort.Ints(ports)
	seenPort := map[int]bool{}
	for _, port := range ports {
		if port <= 0 || port > 65535 || seenPort[port] {
			continue
		}
		seenPort[port] = true
		rules = append(rules, Rule{
			Skuid: snap.GatewayUID, OifName: "lo", Saddr: "127.0.0.1", Daddr: "127.0.0.1",
			L4: "tcp", Sport: fmt.Sprintf("%d", port), Verdict: "accept", Comment: "gw_loop",
		})
	}
	grants := append([]GatewayGrant(nil), snap.GatewayGrants...)
	sort.Slice(grants, func(i, j int) bool {
		if grants[i].IP != grants[j].IP {
			return grants[i].IP < grants[j].IP
		}
		if grants[i].Port != grants[j].Port {
			return grants[i].Port < grants[j].Port
		}
		return grants[i].Bridge < grants[j].Bridge
	})
	seen := map[string]bool{}
	for _, grant := range grants {
		if grant.Bridge == "" || grant.IP == "" || grant.Port <= 0 || grant.Port > 65535 {
			return nil, fmt.Errorf("gateway grant is missing a bridge, address, or port")
		}
		if snap.BridgeOutputIdentity && (grant.IfIndex <= 0 || grant.MAC == "") {
			return nil, fmt.Errorf("gateway grant %s has no interface index or MAC", grant.IP)
		}
		key := grant.Bridge + "|" + grant.IP + "|" + strconv.Itoa(grant.Port)
		if seen[key] {
			continue
		}
		seen[key] = true
		port := fmt.Sprintf("%d", grant.Port)
		rules = append(rules, Rule{
			Skuid: snap.GatewayUID, OifName: grant.Bridge, Daddr: grant.IP,
			L4: "tcp", Dport: port, Verdict: "accept", Comment: "gw_grant",
		})
		rules = append(rules, Rule{
			IifName: grant.Bridge, Saddr: grant.IP, L4: "tcp", Sport: port,
			CT: true, Verdict: "accept", Comment: "gw_reply",
		})
		if snap.BridgeOutputIdentity {
			rules = append(rules, Rule{
				Oif: grant.IfIndex, DstMAC: grant.MAC, Daddr: grant.IP,
				L4: "tcp", Dport: port, Verdict: "accept", Comment: "gw_ident",
			})
		}
	}
	rules = append(rules, Rule{Skuid: snap.GatewayUID, Verdict: "drop", Comment: "gw_terminal"})
	return rules, nil
}

func renderOperational(hooks Hooks, prefix string, rules []Rule) string {
	inChain := hooks.InetChain + "_in"
	outChain := hooks.InetChain + "_out"
	var b strings.Builder
	// Flush keeps an existing chain, so a changed hook or priority would stay.
	// Delete and recreate in the same transaction replaces the chain as well.
	b.WriteString(replaceTables(hooks.InetTable, hooks.BridgeTable))
	fmt.Fprintf(&b, "table inet %s {\n", hooks.InetTable)
	fmt.Fprintf(&b, "  chain %s {\n    type filter hook forward priority %s; policy accept;\n", hooks.InetChain, hooks.InetPriority)
	for _, rule := range rules {
		if rule.L4 == "ip6" || rule.L4 == "arp" || rule.Comment == "probe" || rule.Comment == "probe_reply" || rule.Comment == "probe_terminal" || rule.Comment == "bridge_cross" || strings.HasPrefix(rule.Comment, "gw_") {
			continue
		}
		fmt.Fprintf(&b, "    %s\n", renderRule(rule))
	}
	b.WriteString("  }\n")
	fmt.Fprintf(&b, "  chain %s {\n    type filter hook input priority %s; policy accept;\n", inChain, hooks.InetPriority)
	for _, rule := range rules {
		if rule.Comment == "gw_reply" || rule.Comment == "probe_reply" {
			fmt.Fprintf(&b, "    %s\n", renderRule(rule))
		}
	}
	fmt.Fprintf(&b, "    iifname \"%s*\" counter drop comment \"boot_in\"\n", prefix)
	for _, rule := range rules {
		if rule.Comment == "control" || rule.Comment == "managed_terminal" {
			fmt.Fprintf(&b, "    %s\n", renderRule(rule))
		}
	}
	b.WriteString("  }\n")
	fmt.Fprintf(&b, "  chain %s {\n    type filter hook output priority %s; policy accept;\n", outChain, hooks.InetPriority)
	for _, rule := range rules {
		if rule.Comment == "probe" && rule.Iif > 0 {
			fmt.Fprintf(&b, "    socket cgroupv2 level %d \"%s\" ip daddr %s tcp dport %s counter accept comment \"probe\"\n", rule.Iif, rule.IifName, rule.Daddr, rule.Dport)
		}
		if rule.Comment == "gw_loop" || rule.Comment == "gw_grant" || rule.Comment == "gw_terminal" {
			fmt.Fprintf(&b, "    %s\n", renderGatewayRule(rule))
		}
	}
	for _, rule := range rules {
		if rule.Comment == "probe_terminal" {
			fmt.Fprintf(&b, "    ip daddr %s tcp dport %s counter drop comment \"probe_terminal\"\n", rule.Daddr, rule.Dport)
		}
	}
	b.WriteString("  }\n}\n")
	fmt.Fprintf(&b, "table bridge %s {\n  chain %s {\n    type filter hook prerouting priority %s; policy accept;\n", hooks.BridgeTable, hooks.BridgeChain, hooks.BridgePriority)
	for _, rule := range rules {
		if rule.L4 != "ip6" {
			continue
		}
		// iifname is the port. Container frames enter on a veth, so the bridge
		// name is ibrname. A prefix match on the port would not see them.
		fmt.Fprintf(&b, "    ibrname \"%s\" ether type ip6 counter drop comment \"%s\"\n", rule.IifName, rule.Comment)
	}
	for _, rule := range rules {
		if rule.Comment != "bridge_cross" {
			continue
		}
		fmt.Fprintf(&b, "    ibrname \"%s\" ip daddr %s counter drop comment \"%s\"\n", rule.IifName, rule.Daddr, rule.Comment)
	}
	b.WriteString("  }\n")
	// The operator priority is for the prerouting chain. nftables 1.0.9 rejects
	// dstnat on a bridge forward hook, so this chain uses the filter priority.
	fmt.Fprintf(&b, "  chain %s_fwd {\n    type filter hook forward priority filter; policy accept;\n", hooks.BridgeChain)
	// ARP is forwarded between veths. The terminal drop below would discard a
	// peer's address resolution, so the verified sender is accepted first.
	for _, rule := range rules {
		if rule.Comment != "arp_endpoint" && rule.Comment != "arp_spoof" && rule.Comment != "peer" {
			continue
		}
		fmt.Fprintf(&b, "    %s\n", renderRule(rule))
	}
	fmt.Fprintf(&b, "    ibrname \"%s*\" counter drop comment \"bridge_forward\"\n", prefix)
	b.WriteString("  }\n")
	ident := false
	for _, rule := range rules {
		if rule.Comment == "gw_ident" {
			ident = true
			break
		}
	}
	if ident {
		fmt.Fprintf(&b, "  chain %s_out {\n    type filter hook output priority filter; policy accept;\n", hooks.BridgeChain)
		for _, rule := range rules {
			if rule.Comment == "gw_ident" {
				fmt.Fprintf(&b, "    %s\n", renderGatewayRule(rule))
			}
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func renderGatewayRule(rule Rule) string {
	var parts []string
	if rule.Skuid > 0 {
		parts = append(parts, fmt.Sprintf("meta skuid %d", rule.Skuid))
	}
	if rule.OifName != "" {
		parts = append(parts, fmt.Sprintf("oifname \"%s\"", rule.OifName))
	}
	if rule.Oif > 0 {
		parts = append(parts, fmt.Sprintf("meta oif %d", rule.Oif))
	}
	if rule.DstMAC != "" {
		parts = append(parts, "ether daddr "+rule.DstMAC)
	}
	if rule.Saddr != "" {
		parts = append(parts, "ip saddr "+rule.Saddr)
	}
	if rule.Daddr != "" {
		parts = append(parts, "ip daddr "+rule.Daddr)
	}
	if rule.L4 == "tcp" || rule.L4 == "udp" {
		parts = append(parts, "meta l4proto "+rule.L4)
		if rule.Dport != "" {
			parts = append(parts, "th dport "+rule.Dport)
		}
		if rule.Sport != "" {
			parts = append(parts, "th sport "+rule.Sport)
		}
	}
	if rule.CT {
		parts = append(parts, "ct state established,related")
	}
	parts = append(parts, "counter", rule.Verdict, "comment \""+rule.Comment+"\"")
	return strings.Join(parts, " ")
}

func renderRule(rule Rule) string {
	var parts []string
	if rule.IifName != "" && rule.Comment != "probe" {
		parts = append(parts, fmt.Sprintf("iifname \"%s\"", rule.IifName))
	}
	if rule.Iif > 0 {
		parts = append(parts, fmt.Sprintf("meta iif %d", rule.Iif))
	}
	if rule.MAC != "" {
		parts = append(parts, "ether saddr "+rule.MAC)
	}
	if rule.L4 == "ip6" {
		parts = append(parts, "meta nfproto ipv6")
	}
	if rule.L4 == "arp" && rule.Saddr != "" {
		// ip saddr does not match an ARP frame. The sender protocol address does.
		parts = append(parts, "arp saddr ip "+rule.Saddr)
	} else if rule.L4 == "arp" {
		parts = append(parts, "ether type arp")
	}
	if rule.Saddr != "" && rule.L4 != "arp" {
		parts = append(parts, "ip saddr "+rule.Saddr)
	}
	if rule.Daddr != "" {
		parts = append(parts, "ip daddr "+rule.Daddr)
	}
	if rule.L4 == "tcp" || rule.L4 == "udp" {
		parts = append(parts, "meta l4proto "+rule.L4)
		if rule.Dport != "" {
			parts = append(parts, "th dport "+rule.Dport)
		}
		if rule.Sport != "" {
			parts = append(parts, "th sport "+rule.Sport)
		}
	}
	if rule.CT {
		parts = append(parts, "ct state established,related")
	}
	parts = append(parts, "counter", rule.Verdict, "comment \""+rule.Comment+"\"")
	return strings.Join(parts, " ")
}

// RulesCover checks observed or compiled rules against the snapshot. The
// checks are the architecture requirements, not a copy of the compiler's
// control flow.
func RulesCover(snap PolicySnapshot, rules []Rule) error {
	if err := ValidBridgePrefix(snap.BridgePrefix); err != nil {
		return err
	}
	for _, rule := range rules {
		if rule.Verdict == "accept" && (rule.L4 == "icmp" || strings.Contains(strings.ToLower(rule.Comment), "icmp")) {
			return fmt.Errorf("icmp accept is not an approved rule")
		}
		if rule.Verdict == "accept" && rule.Saddr == "" && rule.Daddr == "" && rule.Iif == 0 && rule.IifName == "" && rule.Oif == 0 && rule.OifName == "" && rule.Skuid == 0 && rule.Comment != "probe" {
			return fmt.Errorf("unconditional accept")
		}
	}
	if !hasRule(rules, func(r Rule) bool {
		return r.Verdict == "drop" && r.IifName == snap.BridgePrefix+"*"
	}) {
		return fmt.Errorf("managed bridge prefix %s has no drop", snap.BridgePrefix)
	}
	for _, net := range snap.Managed {
		if !hasRule(rules, func(r Rule) bool {
			return r.Verdict == "drop" && r.Saddr == net.Prefix && r.Daddr == ""
		}) {
			return fmt.Errorf("managed prefix %s has no terminal drop", net.Prefix)
		}
		if net.Profile == "INTERNAL" && hasRule(rules, func(r Rule) bool {
			return r.Verdict == "accept" && (r.Dport == "80" || r.Dport == "443") && sourceInPrefix(net.Prefix, r.Saddr)
		}) {
			return fmt.Errorf("internal network %s has an external web accept", net.Prefix)
		}
	}
	for _, dst := range snap.Protected {
		dropAt := indexOf(rules, func(r Rule) bool { return r.Verdict == "drop" && r.Daddr == dst })
		if dropAt < 0 {
			return fmt.Errorf("protected destination %s has no drop", dst)
		}
		for i, rule := range rules {
			if rule.Verdict != "accept" || i >= dropAt {
				continue
			}
			if rule.Comment == "peer" || rule.Comment == "control" || rule.Comment == "probe" || rule.Comment == "probe_reply" || rule.Comment == "probe_terminal" || strings.HasPrefix(rule.Comment, "gw_") {
				continue
			}
			if rule.Comment == "dns" && rule.Daddr == snap.Resolver {
				continue
			}
			return fmt.Errorf("accept %q is ordered before the drop for %s", rule.Comment, dst)
		}
	}
	for _, ep := range snap.Endpoints {
		if ep.IfIndex <= 0 || ep.MAC == "" || ep.IP == "" {
			return fmt.Errorf("observed endpoint %s is missing identity", ep.IP)
		}
		if ep.Role == "CONTROL" {
			if !hasRule(rules, func(r Rule) bool {
				return r.Verdict == "accept" && r.Comment == "control" && r.Saddr == ep.IP && r.Daddr == snap.ControlIP && r.Iif == ep.IfIndex
			}) {
				return fmt.Errorf("control endpoint %s has no broker accept", ep.IP)
			}
			if hasRule(rules, func(r Rule) bool { return r.Comment == "peer" && (r.Saddr == ep.IP || r.Daddr == ep.IP) }) {
				return fmt.Errorf("control endpoint %s was given workload peer permission", ep.IP)
			}
		}
		if ep.Role == "WORKLOAD" && ep.Profile == "INTERNET_ENABLED" {
			if !hasRule(rules, func(r Rule) bool {
				return r.Verdict == "accept" && r.Comment == "web" && r.Saddr == ep.IP && r.Dport == "443"
			}) {
				return fmt.Errorf("internet endpoint %s has no https accept", ep.IP)
			}
			denyAt := indexOf(rules, func(r Rule) bool {
				return r.Verdict == "drop" && r.Saddr == ep.IP && r.Dport == "22"
			})
			ctAt := indexOf(rules, func(r Rule) bool { return r.CT && r.Verdict == "accept" && r.Daddr == ep.IP })
			if denyAt < 0 {
				return fmt.Errorf("internet endpoint %s does not drop external tcp 22", ep.IP)
			}
			if ctAt >= 0 && denyAt > ctAt {
				return fmt.Errorf("tcp 22 drop for %s is after an established accept", ep.IP)
			}
		}
	}
	for _, src := range snap.Managed {
		for _, dst := range snap.Managed {
			if src.Bridge == "" || dst.Bridge == "" || src.Bridge == dst.Bridge || src.Prefix == dst.Prefix {
				continue
			}
			if !hasRule(rules, func(r Rule) bool {
				return r.Verdict == "drop" && r.IifName == src.Bridge && r.Daddr == dst.Prefix
			}) {
				return fmt.Errorf("bridge %s has no drop for %s", src.Bridge, dst.Prefix)
			}
		}
	}
	for _, src := range snap.Endpoints {
		for _, dst := range snap.Endpoints {
			if src.Role != "WORKLOAD" || dst.Role != "WORKLOAD" || src.Bridge != dst.Bridge || src.IP == dst.IP {
				continue
			}
			peerAt := indexOf(rules, func(r Rule) bool {
				return r.Verdict == "accept" && r.Comment == "peer" && r.Saddr == src.IP && r.Daddr == dst.IP && r.Iif == src.IfIndex && r.Dport == ""
			})
			termAt := indexOf(rules, func(r Rule) bool { return r.Comment == "managed_terminal" && r.Verdict == "drop" })
			if peerAt < 0 || (termAt >= 0 && peerAt > termAt) {
				return fmt.Errorf("peers %s and %s have no identity accept before the terminal drop", src.IP, dst.IP)
			}
		}
	}
	if err := coverGateway(snap, rules); err != nil {
		return err
	}
	if err := coverProbe(snap, rules); err != nil {
		return err
	}
	return nil
}

func coverProbe(snap PolicySnapshot, rules []Rule) error {
	if snap.ProbeLevel <= 0 {
		if hasRule(rules, func(r Rule) bool {
			return r.Comment == "probe" || r.Comment == "probe_reply" || r.Comment == "probe_terminal"
		}) {
			return fmt.Errorf("probe rule present without a cgroup level")
		}
		return nil
	}
	for _, target := range snap.ProbeTargets {
		port := fmt.Sprintf("%d", target.Port)
		if !hasRule(rules, func(r Rule) bool {
			// nft JSON on the lab kernel omits the cgroup level. A compiled
			// rule still carries it, and a listed rule may only carry the path.
			levelOK := r.Iif == snap.ProbeLevel || r.Iif == 0
			return r.Verdict == "accept" && r.Comment == "probe" && r.Daddr == target.IP && r.Dport == port && levelOK && cgroupPath(r.IifName) == cgroupPath(snap.ProbePath)
		}) {
			return fmt.Errorf("probe target %s:%s has no cgroup accept", target.IP, port)
		}
		if !hasRule(rules, func(r Rule) bool {
			return r.Verdict == "accept" && r.Comment == "probe_reply" && r.Saddr == target.IP && r.Sport == port && r.CT
		}) {
			return fmt.Errorf("probe target %s:%s has no reply accept", target.IP, port)
		}
		if !hasRule(rules, func(r Rule) bool {
			return r.Verdict == "drop" && r.Comment == "probe_terminal" && r.Daddr == target.IP && r.Dport == port
		}) {
			return fmt.Errorf("probe target %s:%s has no terminal drop", target.IP, port)
		}
	}
	return nil
}

func coverGateway(snap PolicySnapshot, rules []Rule) error {
	if snap.GatewayUID == 0 {
		if hasRule(rules, func(r Rule) bool { return strings.HasPrefix(r.Comment, "gw_") }) {
			return fmt.Errorf("gateway rule present without a gateway user id")
		}
		return nil
	}
	termAt := indexOf(rules, func(r Rule) bool {
		return r.Verdict == "drop" && r.Comment == "gw_terminal" && r.Skuid == snap.GatewayUID
	})
	if termAt < 0 {
		return fmt.Errorf("gateway user %d has no terminal drop", snap.GatewayUID)
	}
	bootAt := indexOf(rules, func(r Rule) bool { return r.Comment == "boot_in" && r.Verdict == "drop" })
	if !hasRule(rules, func(r Rule) bool {
		return r.Verdict == "accept" && r.Comment == "gw_loop" && r.Skuid == snap.GatewayUID && r.OifName == "lo"
	}) {
		return fmt.Errorf("gateway user %d has no loopback reply accept", snap.GatewayUID)
	}
	for _, grant := range snap.GatewayGrants {
		port := fmt.Sprintf("%d", grant.Port)
		grantAt := indexOf(rules, func(r Rule) bool {
			return r.Verdict == "accept" && r.Comment == "gw_grant" && r.Skuid == snap.GatewayUID && r.Daddr == grant.IP && r.Dport == port && r.OifName == grant.Bridge
		})
		if grantAt < 0 || grantAt > termAt {
			return fmt.Errorf("gateway grant %s:%d is missing or after the terminal drop", grant.IP, grant.Port)
		}
		replyAt := indexOf(rules, func(r Rule) bool {
			return r.Verdict == "accept" && r.Comment == "gw_reply" && r.Saddr == grant.IP && r.Sport == port && r.CT
		})
		if replyAt < 0 || (bootAt >= 0 && replyAt > bootAt) {
			return fmt.Errorf("gateway reply %s:%d is missing or after the bridge input drop", grant.IP, grant.Port)
		}
		if snap.BridgeOutputIdentity {
			if !hasRule(rules, func(r Rule) bool {
				return r.Verdict == "accept" && r.Comment == "gw_ident" && r.Oif == grant.IfIndex && r.DstMAC == grant.MAC && r.Daddr == grant.IP && r.Dport == port
			}) {
				return fmt.Errorf("gateway identity grant %s:%d is missing", grant.IP, grant.Port)
			}
		}
	}
	for _, rule := range rules {
		if rule.Comment != "gw_grant" || rule.Verdict != "accept" {
			continue
		}
		found := false
		for _, grant := range snap.GatewayGrants {
			if rule.Daddr == grant.IP && rule.Dport == fmt.Sprintf("%d", grant.Port) && rule.OifName == grant.Bridge {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("revoked gateway grant %s:%s is still present", rule.Daddr, rule.Dport)
		}
	}
	return nil
}

func hasRule(rules []Rule, pred func(Rule) bool) bool {
	return indexOf(rules, pred) >= 0
}

func indexOf(rules []Rule, pred func(Rule) bool) int {
	for i, rule := range rules {
		if pred(rule) {
			return i
		}
	}
	return -1
}

func sourceInPrefix(prefix, addr string) bool {
	if prefix == "" || addr == "" {
		return false
	}
	if addr == prefix {
		return true
	}
	_, network, err := net.ParseCIDR(prefix)
	if err != nil {
		return false
	}
	if ip := net.ParseIP(addr); ip != nil {
		return network.Contains(ip)
	}
	ip, _, err := net.ParseCIDR(addr)
	if err != nil {
		return false
	}
	return network.Contains(ip)
}

// ValidBridgePrefix checks the operator device-name prefix. The lab value is
// not a compiled default; an empty prefix is rejected.
func ValidBridgePrefix(prefix string) error {
	if len(prefix) < 3 || len(prefix) > 5 {
		return fmt.Errorf("bridge prefix %q must be 3 to 5 letters", prefix)
	}
	for _, r := range prefix {
		if r < 'a' || r > 'z' {
			return fmt.Errorf("bridge prefix %q is not lowercase letters", prefix)
		}
	}
	return nil
}

// BridgeName is the host device name for one logical network. It stays inside
// the operator prefix so the boot guard can match it before the index exists.
func BridgeName(prefix, resourceID string) (string, error) {
	if err := ValidBridgePrefix(prefix); err != nil {
		return "", err
	}
	if resourceID == "" {
		return "", fmt.Errorf("bridge name requires a resource id")
	}
	sum := sha256Hex(resourceID)
	return prefix + sum[:10], nil
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// BootGuard is the pre-Docker deny script. It has no endpoint accepts.
func BootGuard(inetTable, bridgeTable, priority, prefix string) (string, error) {
	if err := validateIdent(inetTable, "boot inet table"); err != nil {
		return "", err
	}
	if err := validateIdent(bridgeTable, "boot bridge table"); err != nil {
		return "", err
	}
	if err := validatePriority(priority); err != nil {
		return "", err
	}
	if err := ValidBridgePrefix(prefix); err != nil {
		return "", err
	}
	// A frame between two containers enters on a veth, so only ibrname matches
	// it. The declare-then-delete lines let the file be loaded again without
	// duplicating rules.
	return replaceTables(inetTable, bridgeTable) + fmt.Sprintf(`table inet %s {
  chain boot_fwd {
    type filter hook forward priority %s; policy accept;
    iifname "%s*" counter drop comment "boot_fwd"
    oifname "%s*" counter drop comment "boot_fwd_out"
  }
  chain boot_in {
    type filter hook input priority %s; policy accept;
    iifname "%s*" counter drop comment "boot_in"
  }
}
table bridge %s {
  chain boot_pre {
    type filter hook prerouting priority %s; policy accept;
    ibrname "%s*" counter drop comment "boot_l2"
  }
}
`, inetTable, priority, prefix, prefix, priority, prefix, bridgeTable, priority, prefix), nil
}

// replaceTables starts a transaction that replaces both tables.
func replaceTables(inetTable, bridgeTable string) string {
	return fmt.Sprintf("table inet %[1]s\ndelete table inet %[1]s\ntable bridge %[2]s\ndelete table bridge %[2]s\n", inetTable, bridgeTable)
}

// QuarantineTarget is one blocked network. The bridge name still matches after
// the bridge is recreated, and the subnet matches a foreign bridge that took it.
type QuarantineTarget struct {
	Bridge string
	Subnet string
}

// QuarantineScope is everything the quarantine tables block.
type QuarantineScope struct {
	All     bool
	Targets []QuarantineTarget
}

// Empty reports that nothing is quarantined.
func (q QuarantineScope) Empty() bool { return !q.All && len(q.Targets) == 0 }

type quarantineChain struct {
	name, family, hook string
	rules              []Rule
}

func quarantineChains(prefix string, scope QuarantineScope) []quarantineChain {
	fwd := quarantineChain{name: "q_fwd", family: "inet", hook: "forward"}
	in := quarantineChain{name: "q_in", family: "inet", hook: "input"}
	out := quarantineChain{name: "q_out", family: "inet", hook: "output"}
	pre := quarantineChain{name: "q_pre", family: "bridge", hook: "prerouting"}
	drop := func(chain *quarantineChain, rule Rule) {
		rule.Verdict = "drop"
		chain.rules = append(chain.rules, rule)
	}
	names := []string{}
	if scope.All {
		names = append(names, prefix+"*")
	}
	for _, target := range scope.Targets {
		names = append(names, target.Bridge)
		if target.Subnet == "" {
			continue
		}
		drop(&fwd, Rule{Saddr: target.Subnet, Comment: "q_fwd_saddr"})
		drop(&fwd, Rule{Daddr: target.Subnet, Comment: "q_fwd_daddr"})
		drop(&in, Rule{Saddr: target.Subnet, Comment: "q_in_saddr"})
		drop(&out, Rule{Daddr: target.Subnet, Comment: "q_out_daddr"})
		drop(&pre, Rule{Saddr: target.Subnet, Comment: "q_l2_saddr"})
	}
	for _, name := range names {
		drop(&fwd, Rule{IifName: name, Comment: "q_fwd_in"})
		drop(&fwd, Rule{OifName: name, Comment: "q_fwd_out"})
		drop(&in, Rule{IifName: name, Comment: "q_in"})
		drop(&out, Rule{OifName: name, Comment: "q_out"})
		drop(&pre, Rule{IifName: name, Comment: "q_l2"})
	}
	return []quarantineChain{fwd, in, out, pre}
}

// QuarantineGuard renders the whole quarantine set. Loading it replaces the
// previous set in one transaction. It has no host-wide policy drop and touches
// no other table.
func QuarantineGuard(inetTable, bridgeTable, priority, prefix string, scope QuarantineScope) (string, error) {
	if err := validateIdent(inetTable, "quarantine inet table"); err != nil {
		return "", err
	}
	if err := validateIdent(bridgeTable, "quarantine bridge table"); err != nil {
		return "", err
	}
	if err := validatePriority(priority); err != nil {
		return "", err
	}
	if err := ValidBridgePrefix(prefix); err != nil {
		return "", err
	}
	if scope.Empty() {
		return "", fmt.Errorf("quarantine scope is empty")
	}
	for _, target := range scope.Targets {
		if !strings.HasPrefix(target.Bridge, prefix) || validateIdent(target.Bridge, "quarantine bridge") != nil {
			return "", fmt.Errorf("quarantine bridge %q is not a managed bridge name", target.Bridge)
		}
		if target.Subnet != "" {
			if _, err := ParseCIDR(target.Subnet); err != nil {
				return "", err
			}
		}
	}
	var b strings.Builder
	b.WriteString(replaceTables(inetTable, bridgeTable))
	for _, family := range []string{"inet", "bridge"} {
		table := inetTable
		if family == "bridge" {
			table = bridgeTable
		}
		fmt.Fprintf(&b, "table %s %s {\n", family, table)
		for _, chain := range quarantineChains(prefix, scope) {
			if chain.family != family {
				continue
			}
			fmt.Fprintf(&b, "  chain %s {\n    type filter hook %s priority %s; policy accept;\n", chain.name, chain.hook, priority)
			for _, rule := range chain.rules {
				b.WriteString("    " + quarantineMatch(family, rule) + fmt.Sprintf(" counter drop comment \"%s\"\n", rule.Comment))
			}
			b.WriteString("  }\n")
		}
		b.WriteString("}\n")
	}
	return b.String(), nil
}

func quarantineMatch(family string, rule Rule) string {
	switch {
	case rule.IifName != "" && family == "bridge":
		return fmt.Sprintf("ibrname \"%s\"", rule.IifName)
	case rule.IifName != "":
		return fmt.Sprintf("iifname \"%s\"", rule.IifName)
	case rule.OifName != "":
		return fmt.Sprintf("oifname \"%s\"", rule.OifName)
	case rule.Saddr != "":
		return "ip saddr " + rule.Saddr
	default:
		return "ip daddr " + rule.Daddr
	}
}

// QuarantineCovers reports whether the listed kernel rules hold every drop the
// scope needs.
func QuarantineCovers(prefix string, scope QuarantineScope, observed []Rule) error {
	for _, chain := range quarantineChains(prefix, scope) {
		for _, want := range chain.rules {
			if !hasRule(observed, func(r Rule) bool { return r == want }) {
				return fmt.Errorf("quarantine drop %s for %s%s%s%s is not in the kernel", want.Comment, want.IifName, want.OifName, want.Saddr, want.Daddr)
			}
		}
	}
	return nil
}

func validateHooks(hooks Hooks) error {
	if err := validateIdent(hooks.InetTable, "inet table"); err != nil {
		return err
	}
	if err := validateIdent(hooks.InetChain, "inet chain"); err != nil {
		return err
	}
	if err := validateIdent(hooks.BridgeTable, "bridge table"); err != nil {
		return err
	}
	if err := validateIdent(hooks.BridgeChain, "bridge chain"); err != nil {
		return err
	}
	if err := validatePriority(hooks.InetPriority); err != nil {
		return fmt.Errorf("inet priority: %w", err)
	}
	if err := validatePriority(hooks.BridgePriority); err != nil {
		return fmt.Errorf("bridge priority: %w", err)
	}
	return nil
}

func validateIdent(name, what string) error {
	if name == "" {
		return fmt.Errorf("%s is required", what)
	}
	for i, r := range name {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9')
		if !ok {
			return fmt.Errorf("%s %q is not an nft identifier", what, name)
		}
	}
	return nil
}

func validatePriority(text string) error {
	if text == "" || strings.ContainsAny(text, "{}\n;") {
		return fmt.Errorf("priority %q is empty or not a single expression", text)
	}
	return nil
}

// ParseNFTJSON reads an nftables JSON listing into rules. An accept whose
// match is not understood is rejected so an unknown permit cannot verify.
func ParseNFTJSON(raw []byte) ([]Rule, error) {
	var doc struct {
		NFTables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var rules []Rule
	for _, item := range doc.NFTables {
		rawRule, ok := item["rule"]
		if !ok {
			continue
		}
		var body struct {
			Comment string            `json:"comment"`
			Expr    []json.RawMessage `json:"expr"`
		}
		if err := json.Unmarshal(rawRule, &body); err != nil {
			return nil, err
		}
		rule := Rule{Comment: body.Comment}
		understood := true
		for _, expr := range body.Expr {
			var kind map[string]json.RawMessage
			if err := json.Unmarshal(expr, &kind); err != nil {
				return nil, err
			}
			switch {
			case hasKey(kind, "drop"):
				rule.Verdict = "drop"
			case hasKey(kind, "accept"):
				rule.Verdict = "accept"
			case hasKey(kind, "counter"):
				continue
			case hasKey(kind, "match"):
				if err := applyMatch(&rule, kind["match"]); err != nil {
					understood = false
				}
			default:
				understood = false
			}
		}
		if rule.Verdict == "accept" && !understood {
			return nil, fmt.Errorf("accept comment %q has an unparsed match", rule.Comment)
		}
		if rule.Verdict == "" {
			continue
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func hasKey(item map[string]json.RawMessage, key string) bool {
	_, ok := item[key]
	return ok
}

func applyMatch(rule *Rule, raw json.RawMessage) error {
	var match struct {
		Left  json.RawMessage `json:"left"`
		Right json.RawMessage `json:"right"`
	}
	if err := json.Unmarshal(raw, &match); err != nil {
		return err
	}
	var left map[string]json.RawMessage
	if err := json.Unmarshal(match.Left, &left); err != nil {
		return err
	}
	if _, ok := left["ct"]; ok {
		rule.CT = true
		return nil
	}
	if socket, ok := left["socket"]; ok {
		var body struct {
			Key   string `json:"key"`
			Level int    `json:"level"`
		}
		if err := json.Unmarshal(socket, &body); err != nil {
			return err
		}
		if body.Key != "cgroupv2" {
			return fmt.Errorf("socket match %s level %d", body.Key, body.Level)
		}
		path, err := jsonString(match.Right)
		if err != nil {
			return err
		}
		if path == "" {
			return fmt.Errorf("socket match %s has no cgroup path", body.Key)
		}
		rule.Iif = body.Level
		rule.IifName = cgroupPath(path)
		return nil
	}
	right, err := jsonString(match.Right)
	if err != nil {
		return err
	}
	if payload, ok := left["payload"]; ok {
		var body struct {
			Protocol string `json:"protocol"`
			Field    string `json:"field"`
		}
		if err := json.Unmarshal(payload, &body); err != nil {
			return err
		}
		switch body.Field {
		case "saddr", "saddr ip":
			if body.Protocol == "ether" {
				rule.MAC = right
			} else {
				rule.Saddr = right
				if body.Protocol == "arp" || body.Field == "saddr ip" {
					rule.L4 = "arp"
				}
			}
		case "daddr":
			if body.Protocol == "ether" {
				rule.DstMAC = right
			} else {
				rule.Daddr = right
			}
		case "dport":
			rule.Dport = right
			rule.L4 = body.Protocol
		case "sport":
			rule.Sport = right
			rule.L4 = body.Protocol
		case "type":
			if body.Protocol == "ether" && (right == "arp" || right == "2054") {
				rule.L4 = "arp"
				return nil
			}
			if body.Protocol == "ether" && right == "ip6" {
				rule.L4 = "ip6"
				return nil
			}
			return fmt.Errorf("payload field %s", body.Field)
		default:
			return fmt.Errorf("payload field %s", body.Field)
		}
		return nil
	}
	if meta, ok := left["meta"]; ok {
		var body struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(meta, &body); err != nil {
			return err
		}
		switch body.Key {
		case "iifname", "ibrname":
			rule.IifName = right
		case "oifname":
			rule.OifName = right
		case "iif":
			n, err := interfaceIndex(right)
			if err != nil {
				return err
			}
			rule.Iif = n
		case "oif":
			n, err := interfaceIndex(right)
			if err != nil {
				return err
			}
			rule.Oif = n
		case "skuid":
			n, err := strconv.ParseUint(right, 10, 32)
			if err != nil || n == 0 {
				return fmt.Errorf("skuid %q is not a user id", right)
			}
			rule.Skuid = uint32(n)
		case "nfproto":
			if right == "ipv6" {
				rule.L4 = "ip6"
			}
		case "l4proto":
			rule.L4 = right
		default:
			return fmt.Errorf("meta key %s", body.Key)
		}
		return nil
	}
	return fmt.Errorf("unparsed match")
}

// interfaceIndex reads an nftables iif match. nftables 1.0.9 prints the
// numeric index only while that index is not a live device. Once the veth
// exists, the same match is listed as the current interface name. The index
// is what the snapshot stored, so a live name is resolved back to it.
func interfaceIndex(right string) (int, error) {
	if n, err := strconv.Atoi(right); err == nil && n > 0 {
		return n, nil
	}
	iface, err := net.InterfaceByName(right)
	if err != nil || iface.Index <= 0 {
		return 0, fmt.Errorf("interface %q is not a current index", right)
	}
	return iface.Index, nil
}

func jsonString(raw json.RawMessage) (string, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String(), nil
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		return fmt.Sprintf("%d", int(num)), nil
	}
	var prefix struct {
		Addr string `json:"addr"`
		Len  int    `json:"len"`
	}
	if err := json.Unmarshal(raw, &prefix); err == nil && prefix.Addr != "" {
		return fmt.Sprintf("%s/%d", prefix.Addr, prefix.Len), nil
	}
	// nftables 1.0.9 wraps a prefix match as {"prefix":{"addr":"...","len":N}}.
	var wrapped struct {
		Prefix struct {
			Addr string `json:"addr"`
			Len  int    `json:"len"`
		} `json:"prefix"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Prefix.Addr != "" {
		return fmt.Sprintf("%s/%d", wrapped.Prefix.Addr, wrapped.Prefix.Len), nil
	}
	return "", fmt.Errorf("match right-hand side %s", raw)
}
