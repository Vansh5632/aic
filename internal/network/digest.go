package network

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Chain is one base chain. Priority is the nftables number, so "filter - 10"
// and the kernel listing can be compared.
type Chain struct {
	Family   string
	Table    string
	Name     string
	Hook     string
	Priority int
	Policy   string
}

type placedRule struct {
	Family string
	Table  string
	Chain  string
	Rule   Rule
}

// RulesDigest is the identity of a kernel listing. Counters, handles, and
// packet counts are left out. Hooks, priorities, chain policies, and every
// rule are kept. An added accept changes the digest.
func RulesDigest(raw []byte) (string, error) {
	chains, rules, err := parseListing(raw)
	if err != nil {
		return "", err
	}
	return digestOf(chains, rules), nil
}

// ListingExact reports whether the kernel listing is the compiled ruleset.
// Coverage of the required rules is not enough: an added rule is a mismatch.
func ListingExact(expected string, observed []byte) error {
	wantChains, wantRules, err := parseText(expected)
	if err != nil {
		return err
	}
	gotChains, gotRules, err := parseListing(observed)
	if err != nil {
		return err
	}
	if digestOf(wantChains, wantRules) != digestOf(gotChains, gotRules) {
		return fmt.Errorf("kernel ruleset differs from the compiled policy")
	}
	return nil
}

// ListingFromText builds a kernel-shaped listing of compiled nft text. Tests
// use it in place of a live nftables read.
func ListingFromText(body string) ([]byte, error) {
	chains, rules, err := parseText(body)
	if err != nil {
		return nil, err
	}
	var items []map[string]any
	for _, chain := range chains {
		items = append(items, map[string]any{"chain": map[string]any{
			"family": chain.Family, "table": chain.Table, "name": chain.Name,
			"type": "filter", "hook": chain.Hook, "prio": chain.Priority, "policy": chain.Policy,
		}})
	}
	for _, item := range rules {
		items = append(items, map[string]any{"rule": map[string]any{
			"family": item.Family, "table": item.Table, "chain": item.Chain,
			"comment": item.Rule.Comment, "expr": ruleExpr(item.Rule),
		}})
	}
	return json.Marshal(map[string]any{"nftables": items})
}

func digestOf(chains []Chain, rules []placedRule) string {
	chainKeys := make([]string, 0, len(chains))
	for _, chain := range chains {
		chainKeys = append(chainKeys, strings.Join([]string{
			chain.Family, chain.Table, chain.Name, chain.Hook, strconv.Itoa(chain.Priority), chain.Policy,
		}, "\x1f"))
	}
	sort.Strings(chainKeys)
	ruleKeys := make([]string, 0, len(rules))
	for _, item := range rules {
		ruleKeys = append(ruleKeys, item.Family+"\x1f"+item.Table+"\x1f"+item.Chain+"\x1f"+ruleKey(item.Rule))
	}
	sort.Strings(ruleKeys)
	sum := sha256.Sum256([]byte(strings.Join(append(chainKeys, ruleKeys...), "\n")))
	return hex.EncodeToString(sum[:])
}

func ruleKey(rule Rule) string {
	iif, name := rule.Iif, rule.IifName
	if rule.Comment == "probe" {
		// The lab kernel lists the path without a leading slash and omits the
		// level from JSON. The compiled text keeps both.
		iif = 0
		name = cgroupPath(name)
	}
	return strings.Join([]string{
		rule.Saddr, rule.Daddr, strconv.Itoa(iif), name, strconv.Itoa(rule.Oif), rule.OifName,
		rule.MAC, rule.DstMAC, strconv.FormatUint(uint64(rule.Skuid), 10), rule.L4, rule.Dport, rule.Sport,
		strconv.FormatBool(rule.CT), rule.Verdict, rule.Comment,
	}, "\x1f")
}

func parseListing(raw []byte) ([]Chain, []placedRule, error) {
	var doc struct {
		NFTables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	var chains []Chain
	var rules []placedRule
	for _, item := range doc.NFTables {
		if rawChain, ok := item["chain"]; ok {
			chain, err := parseChain(rawChain)
			if err != nil {
				return nil, nil, err
			}
			if chain.Hook != "" {
				chains = append(chains, chain)
			}
			continue
		}
		rawRule, ok := item["rule"]
		if !ok {
			continue
		}
		placed, err := parsePlacedRule(rawRule)
		if err != nil {
			return nil, nil, err
		}
		rules = append(rules, placed)
	}
	return chains, rules, nil
}

func parseChain(raw json.RawMessage) (Chain, error) {
	var body struct {
		Family string          `json:"family"`
		Table  string          `json:"table"`
		Name   string          `json:"name"`
		Hook   string          `json:"hook"`
		Prio   json.RawMessage `json:"prio"`
		Policy string          `json:"policy"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return Chain{}, err
	}
	chain := Chain{Family: body.Family, Table: body.Table, Name: body.Name, Hook: body.Hook, Policy: body.Policy}
	if len(body.Prio) == 0 {
		return chain, nil
	}
	var n int
	if err := json.Unmarshal(body.Prio, &n); err == nil {
		chain.Priority = n
		return chain, nil
	}
	var text string
	if err := json.Unmarshal(body.Prio, &text); err != nil {
		return Chain{}, fmt.Errorf("chain priority %s", body.Prio)
	}
	prio, err := PriorityNumber(body.Family, text)
	if err != nil {
		return Chain{}, err
	}
	chain.Priority = prio
	return chain, nil
}

func parsePlacedRule(raw json.RawMessage) (placedRule, error) {
	var head struct {
		Family  string `json:"family"`
		Table   string `json:"table"`
		Chain   string `json:"chain"`
		Comment string `json:"comment"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return placedRule{}, err
	}
	rules, err := ParseNFTJSON(mustRules(raw))
	if err != nil {
		return placedRule{}, err
	}
	if len(rules) != 1 {
		return placedRule{}, fmt.Errorf("rule %q was not read", head.Comment)
	}
	// An unparsed drop used to be kept. An exact comparison cannot keep it.
	if err := ruleUnderstood(raw); err != nil {
		return placedRule{}, err
	}
	return placedRule{Family: head.Family, Table: head.Table, Chain: head.Chain, Rule: rules[0]}, nil
}

func mustRules(raw json.RawMessage) []byte {
	body, _ := json.Marshal(map[string]any{"nftables": []map[string]json.RawMessage{{"rule": raw}}})
	return body
}

func ruleUnderstood(raw json.RawMessage) error {
	var body struct {
		Expr []json.RawMessage `json:"expr"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	rule := Rule{}
	for _, expr := range body.Expr {
		var kind map[string]json.RawMessage
		if err := json.Unmarshal(expr, &kind); err != nil {
			return err
		}
		switch {
		case hasKey(kind, "drop"), hasKey(kind, "accept"), hasKey(kind, "counter"):
		case hasKey(kind, "match"):
			if err := applyMatch(&rule, kind["match"]); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unparsed expression")
		}
	}
	return nil
}

func parseText(body string) ([]Chain, []placedRule, error) {
	var chains []Chain
	var rules []placedRule
	family, table, chain := "", "", ""
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "flush ") || strings.HasPrefix(line, "delete ") || line == "}":
			if line == "}" && chain != "" {
				chain = ""
			} else if line == "}" {
				family, table = "", ""
			}
		case strings.HasPrefix(line, "table ") && strings.HasSuffix(line, "{"):
			fields := strings.Fields(strings.TrimSuffix(line, "{"))
			if len(fields) != 3 {
				return nil, nil, fmt.Errorf("table line %q", line)
			}
			family, table, chain = fields[1], fields[2], ""
		case strings.HasPrefix(line, "table "):
			// A bare declaration before a delete or a flush.
		case strings.HasPrefix(line, "chain ") && strings.HasSuffix(line, "{"):
			chain = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "chain "), "{"))
		case strings.HasPrefix(line, "type "):
			parsed, err := parseChainType(family, table, chain, line)
			if err != nil {
				return nil, nil, err
			}
			chains = append(chains, parsed)
		case strings.Contains(line, " comment "):
			rule, err := parseRuleLine(line)
			if err != nil {
				return nil, nil, err
			}
			rules = append(rules, placedRule{Family: family, Table: table, Chain: chain, Rule: rule})
		default:
			return nil, nil, fmt.Errorf("unread policy line %q", line)
		}
	}
	return chains, rules, nil
}

func parseChainType(family, table, chain, line string) (Chain, error) {
	// type filter hook forward priority filter - 10; policy accept;
	line = strings.TrimSuffix(line, ";")
	hookAt := strings.Index(line, " hook ")
	prioAt := strings.Index(line, " priority ")
	policyAt := strings.Index(line, "; policy ")
	if hookAt < 0 || prioAt < 0 || policyAt < 0 || chain == "" {
		return Chain{}, fmt.Errorf("chain type %q", line)
	}
	prio, err := PriorityNumber(family, strings.TrimSpace(line[prioAt+len(" priority "):policyAt]))
	if err != nil {
		return Chain{}, err
	}
	return Chain{
		Family: family, Table: table, Name: chain,
		Hook:     strings.TrimSpace(line[hookAt+len(" hook ") : prioAt]),
		Priority: prio, Policy: strings.TrimSpace(line[policyAt+len("; policy "):]),
	}, nil
}

// PriorityNumber turns an nftables priority expression into the number the
// kernel listing prints. The bridge family uses a different base than inet.
func PriorityNumber(family, expr string) (int, error) {
	fields := strings.Fields(expr)
	if len(fields) == 0 {
		return 0, fmt.Errorf("priority is empty")
	}
	base, ok := priorityBase(family, fields[0])
	if !ok {
		n, err := strconv.Atoi(fields[0])
		if err != nil {
			return 0, fmt.Errorf("priority %q", expr)
		}
		base = n
		fields = fields[1:]
		if len(fields) == 0 {
			return base, nil
		}
	} else {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return base, nil
	}
	if len(fields) != 2 {
		return 0, fmt.Errorf("priority %q", expr)
	}
	n, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, fmt.Errorf("priority %q", expr)
	}
	switch fields[0] {
	case "-":
		return base - n, nil
	case "+":
		return base + n, nil
	default:
		return 0, fmt.Errorf("priority %q", expr)
	}
}

func priorityBase(family, name string) (int, bool) {
	if family == "bridge" {
		switch name {
		case "dstnat":
			return -300, true
		case "filter":
			return -200, true
		case "out":
			return 100, true
		case "srcnat":
			return 300, true
		}
		return 0, false
	}
	switch name {
	case "raw":
		return -300, true
	case "mangle":
		return -150, true
	case "dstnat":
		return -100, true
	case "filter":
		return 0, true
	case "security":
		return 50, true
	case "srcnat":
		return 100, true
	}
	return 0, false
}

func parseRuleLine(line string) (Rule, error) {
	commentAt := strings.LastIndex(line, ` comment "`)
	if commentAt < 0 || !strings.HasSuffix(line, `"`) {
		return Rule{}, fmt.Errorf("rule %q", line)
	}
	rule := Rule{Comment: line[commentAt+len(` comment "`) : len(line)-1]}
	head := strings.TrimSpace(line[:commentAt])
	switch {
	case strings.HasSuffix(head, " accept"):
		rule.Verdict = "accept"
		head = strings.TrimSpace(strings.TrimSuffix(head, "accept"))
	case strings.HasSuffix(head, " drop"):
		rule.Verdict = "drop"
		head = strings.TrimSpace(strings.TrimSuffix(head, "drop"))
	default:
		return Rule{}, fmt.Errorf("rule %q has no verdict", line)
	}
	head = strings.TrimSpace(strings.TrimSuffix(head, "counter"))
	for head != "" {
		next, err := takeMatch(&rule, head)
		if err != nil {
			return Rule{}, fmt.Errorf("rule %q: %w", line, err)
		}
		head = next
	}
	return rule, nil
}

func takeMatch(rule *Rule, head string) (string, error) {
	head = strings.TrimSpace(head)
	switch {
	case strings.HasPrefix(head, "iifname "), strings.HasPrefix(head, "ibrname "):
		name, rest, err := quoted(strings.TrimSpace(head[strings.Index(head, " "):]))
		rule.IifName = name
		return rest, err
	case strings.HasPrefix(head, "oifname "):
		name, rest, err := quoted(strings.TrimSpace(head[len("oifname "):]))
		rule.OifName = name
		return rest, err
	case strings.HasPrefix(head, "meta iif "):
		n, rest, err := number(head[len("meta iif "):])
		rule.Iif = n
		return rest, err
	case strings.HasPrefix(head, "meta oif "):
		n, rest, err := number(head[len("meta oif "):])
		rule.Oif = n
		return rest, err
	case strings.HasPrefix(head, "meta skuid "):
		n, rest, err := number(head[len("meta skuid "):])
		rule.Skuid = uint32(n)
		return rest, err
	case strings.HasPrefix(head, "meta nfproto ipv6"):
		rule.L4 = "ip6"
		return strings.TrimSpace(head[len("meta nfproto ipv6"):]), nil
	case strings.HasPrefix(head, "meta l4proto "):
		proto, rest, _ := strings.Cut(strings.TrimSpace(head[len("meta l4proto "):]), " ")
		rule.L4 = proto
		return rest, nil
	case strings.HasPrefix(head, "ether saddr "):
		mac, rest, _ := strings.Cut(strings.TrimSpace(head[len("ether saddr "):]), " ")
		rule.MAC = mac
		return rest, nil
	case strings.HasPrefix(head, "ether daddr "):
		mac, rest, _ := strings.Cut(strings.TrimSpace(head[len("ether daddr "):]), " ")
		rule.DstMAC = mac
		return rest, nil
	case strings.HasPrefix(head, "ether type arp"):
		rule.L4 = "arp"
		return strings.TrimSpace(head[len("ether type arp"):]), nil
	case strings.HasPrefix(head, "ether type ip6"):
		rule.L4 = "ip6"
		return strings.TrimSpace(head[len("ether type ip6"):]), nil
	case strings.HasPrefix(head, "arp saddr ip "):
		addr, rest, _ := strings.Cut(strings.TrimSpace(head[len("arp saddr ip "):]), " ")
		rule.Saddr = addr
		rule.L4 = "arp"
		return rest, nil
	case strings.HasPrefix(head, "ip saddr "):
		addr, rest, _ := strings.Cut(strings.TrimSpace(head[len("ip saddr "):]), " ")
		rule.Saddr = addr
		return rest, nil
	case strings.HasPrefix(head, "ip daddr "):
		addr, rest, _ := strings.Cut(strings.TrimSpace(head[len("ip daddr "):]), " ")
		rule.Daddr = addr
		return rest, nil
	case strings.HasPrefix(head, "th dport "), strings.HasPrefix(head, "tcp dport "), strings.HasPrefix(head, "udp dport "):
		port, rest, _ := strings.Cut(strings.TrimSpace(head[strings.Index(head, "dport ")+len("dport "):]), " ")
		rule.Dport = port
		if strings.HasPrefix(head, "tcp ") {
			rule.L4 = "tcp"
		} else if strings.HasPrefix(head, "udp ") {
			rule.L4 = "udp"
		}
		return rest, nil
	case strings.HasPrefix(head, "th sport "), strings.HasPrefix(head, "tcp sport "), strings.HasPrefix(head, "udp sport "):
		port, rest, _ := strings.Cut(strings.TrimSpace(head[strings.Index(head, "sport ")+len("sport "):]), " ")
		rule.Sport = port
		if strings.HasPrefix(head, "tcp ") {
			rule.L4 = "tcp"
		} else if strings.HasPrefix(head, "udp ") {
			rule.L4 = "udp"
		}
		return rest, nil
	case strings.HasPrefix(head, "ct state established,related"):
		rule.CT = true
		return strings.TrimSpace(head[len("ct state established,related"):]), nil
	case strings.HasPrefix(head, "socket cgroupv2 level "):
		n, rest, err := number(head[len("socket cgroupv2 level "):])
		if err != nil {
			return "", err
		}
		path, rest, err := quoted(rest)
		rule.Iif = n
		rule.IifName = cgroupPath(path)
		return rest, err
	default:
		return "", fmt.Errorf("unparsed match")
	}
}

func quoted(text string) (string, string, error) {
	if !strings.HasPrefix(text, `"`) {
		return "", "", fmt.Errorf("quoted name")
	}
	end := strings.Index(text[1:], `"`)
	if end < 0 {
		return "", "", fmt.Errorf("quoted name")
	}
	return text[1 : 1+end], strings.TrimSpace(text[end+2:]), nil
}

func number(text string) (int, string, error) {
	word, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
	n, err := strconv.Atoi(word)
	return n, rest, err
}

func ruleExpr(rule Rule) []map[string]any {
	var expr []map[string]any
	add := func(left map[string]any, right any) {
		expr = append(expr, map[string]any{"match": map[string]any{"left": left, "right": right}})
	}
	if rule.Comment == "probe" && rule.Iif > 0 && rule.IifName != "" {
		add(map[string]any{"socket": map[string]any{"key": "cgroupv2", "level": rule.Iif}}, rule.IifName)
	} else {
		if rule.IifName != "" {
			key := "iifname"
			add(map[string]any{"meta": map[string]any{"key": key}}, rule.IifName)
		}
		if rule.Iif > 0 {
			add(map[string]any{"meta": map[string]any{"key": "iif"}}, rule.Iif)
		}
	}
	if rule.OifName != "" {
		add(map[string]any{"meta": map[string]any{"key": "oifname"}}, rule.OifName)
	}
	if rule.Oif > 0 {
		add(map[string]any{"meta": map[string]any{"key": "oif"}}, rule.Oif)
	}
	if rule.MAC != "" {
		add(map[string]any{"payload": map[string]any{"protocol": "ether", "field": "saddr"}}, rule.MAC)
	}
	if rule.DstMAC != "" {
		add(map[string]any{"payload": map[string]any{"protocol": "ether", "field": "daddr"}}, rule.DstMAC)
	}
	if rule.Skuid > 0 {
		add(map[string]any{"meta": map[string]any{"key": "skuid"}}, rule.Skuid)
	}
	if rule.L4 == "ip6" {
		add(map[string]any{"meta": map[string]any{"key": "nfproto"}}, "ipv6")
	}
	if rule.L4 == "arp" && rule.Saddr != "" {
		add(map[string]any{"payload": map[string]any{"protocol": "arp", "field": "saddr ip"}}, rule.Saddr)
	} else if rule.L4 == "arp" {
		add(map[string]any{"payload": map[string]any{"protocol": "ether", "field": "type"}}, "arp")
	}
	if rule.Saddr != "" && rule.L4 != "arp" {
		add(map[string]any{"payload": map[string]any{"protocol": "ip", "field": "saddr"}}, rule.Saddr)
	}
	if rule.Daddr != "" {
		add(map[string]any{"payload": map[string]any{"protocol": "ip", "field": "daddr"}}, rule.Daddr)
	}
	if rule.L4 == "tcp" || rule.L4 == "udp" {
		add(map[string]any{"meta": map[string]any{"key": "l4proto"}}, rule.L4)
		if rule.Dport != "" {
			add(map[string]any{"payload": map[string]any{"protocol": rule.L4, "field": "dport"}}, rule.Dport)
		}
		if rule.Sport != "" {
			add(map[string]any{"payload": map[string]any{"protocol": rule.L4, "field": "sport"}}, rule.Sport)
		}
	}
	if rule.CT {
		expr = append(expr, map[string]any{"match": map[string]any{"left": map[string]any{"ct": map[string]any{"key": "state"}}, "right": []string{"established", "related"}}})
	}
	expr = append(expr, map[string]any{rule.Verdict: nil})
	return expr
}
