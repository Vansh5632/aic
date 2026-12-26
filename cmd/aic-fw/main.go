package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/vansh5632/aic/internal/network"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var code int
	switch os.Args[1] {
	case "apply":
		code = apply(os.Args[2:])
	case "inspect":
		code = inspect(os.Args[2:])
	case "quarantine":
		code = quarantine(os.Args[2:])
	case "remove":
		code = remove(os.Args[2:])
	case "retire-boot":
		code = retireBoot(os.Args[2:])
	case "boot-state":
		code = bootState(os.Args[2:])
	case "boot":
		code = writeBoot(os.Args[2:])
	default:
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: aic-fw apply|inspect|quarantine|remove|retire-boot|boot-state|boot")
}

func apply(args []string) int {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	policy := fs.String("policy", "", "root-owned nft policy file")
	inetTable := fs.String("inet-table", "", "inet table name")
	bridgeTable := fs.String("bridge-table", "", "bridge table name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *policy == "" || *inetTable == "" || *bridgeTable == "" {
		fmt.Fprintln(os.Stderr, "policy, inet table, and bridge table are required")
		return 2
	}
	if err := policyFileOK(*policy); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	body, err := os.ReadFile(*policy)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := nftStdin(body, "-f", "-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	out, err := observed(*inetTable, *bridgeTable)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Stdout.Write(out)
	return 0
}

func inspect(args []string) int {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	inetTable := fs.String("inet-table", "", "inet table name")
	bridgeTable := fs.String("bridge-table", "", "bridge table name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *inetTable == "" || *bridgeTable == "" {
		fmt.Fprintln(os.Stderr, "inet table and bridge table are required")
		return 2
	}
	out, err := inspectTables(*inetTable, *bridgeTable)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Stdout.Write(out)
	return 0
}

func quarantine(args []string) int {
	fs := flag.NewFlagSet("quarantine", flag.ContinueOnError)
	inetTable := fs.String("inet-table", "", "inet table name")
	bridgeTable := fs.String("bridge-table", "", "bridge table name")
	priority := fs.String("priority", "", "hook priority expression")
	prefix := fs.String("prefix", "", "bridge name prefix")
	var scope network.QuarantineScope
	fs.BoolVar(&scope.All, "all", false, "block every managed network")
	fs.Func("target", "blocked network as BRIDGE or BRIDGE=SUBNET; repeatable", func(value string) error {
		bridge, subnet, _ := strings.Cut(value, "=")
		scope.Targets = append(scope.Targets, network.QuarantineTarget{Bridge: bridge, Subnet: subnet})
		return nil
	})
	clear := fs.Bool("clear", false, "remove the quarantine tables")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *clear != scope.Empty() {
		fmt.Fprintln(os.Stderr, "quarantine needs either a scope or --clear")
		return 2
	}
	if *clear {
		if *inetTable == "" || *bridgeTable == "" {
			fmt.Fprintln(os.Stderr, "inet table and bridge table are required")
			return 2
		}
		if code := deleteTables(*inetTable, *bridgeTable); code != 0 {
			return code
		}
		fmt.Println(`{"nftables":[]}`)
		return 0
	}
	body, err := network.QuarantineGuard(*inetTable, *bridgeTable, *priority, *prefix, scope)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := nftStdin([]byte(body), "-f", "-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	out, err := observed(*inetTable, *bridgeTable)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Stdout.Write(out)
	return 0
}

func remove(args []string) int {
	fs := flag.NewFlagSet("remove", flag.ContinueOnError)
	inetTable := fs.String("inet-table", "", "inet table name")
	bridgeTable := fs.String("bridge-table", "", "bridge table name")
	var protected []string
	fs.Func("protect", "table name that remove must not delete", func(value string) error {
		protected = append(protected, value)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *inetTable == "" || *bridgeTable == "" {
		fmt.Fprintln(os.Stderr, "inet table and bridge table are required")
		return 2
	}
	if err := refuseProtected(*inetTable, protected); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := refuseProtected(*bridgeTable, protected); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return deleteTables(*inetTable, *bridgeTable)
}

func retireBoot(args []string) int {
	fs := flag.NewFlagSet("retire-boot", flag.ContinueOnError)
	inetTable := fs.String("inet-table", "", "boot inet table name")
	bridgeTable := fs.String("bridge-table", "", "boot bridge table name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *inetTable == "" || *bridgeTable == "" {
		fmt.Fprintln(os.Stderr, "boot inet table and bridge table are required")
		return 2
	}
	return deleteTables(*inetTable, *bridgeTable)
}

// bootState prints whether any boot guard table is loaded.
func bootState(args []string) int {
	fs := flag.NewFlagSet("boot-state", flag.ContinueOnError)
	inetTable := fs.String("inet-table", "", "boot inet table name")
	bridgeTable := fs.String("bridge-table", "", "boot bridge table name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *inetTable == "" || *bridgeTable == "" {
		fmt.Fprintln(os.Stderr, "boot inet table and bridge table are required")
		return 2
	}
	loaded, err := nft("-j", "list", "tables")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var doc struct {
		NFTables []struct {
			Table struct{ Family, Name string }
		}
	}
	if err := json.Unmarshal([]byte(loaded), &doc); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	state := "absent"
	for _, item := range doc.NFTables {
		if (item.Table.Family == "inet" && item.Table.Name == *inetTable) ||
			(item.Table.Family == "bridge" && item.Table.Name == *bridgeTable) {
			state = "present"
		}
	}
	fmt.Println(state)
	return 0
}

func writeBoot(args []string) int {
	fs := flag.NewFlagSet("boot", flag.ContinueOnError)
	out := fs.String("out", "", "boot policy path")
	inetTable := fs.String("inet-table", "", "boot inet table name")
	bridgeTable := fs.String("bridge-table", "", "boot bridge table name")
	priority := fs.String("priority", "", "hook priority expression")
	prefix := fs.String("prefix", "", "bridge name prefix")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	body, err := network.BootGuard(*inetTable, *bridgeTable, *priority, *prefix)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *out == "" {
		os.Stdout.WriteString(body)
		return 0
	}
	if err := os.WriteFile(*out, []byte(body), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func refuseProtected(name string, protected []string) error {
	for _, item := range protected {
		if item != "" && item == name {
			return fmt.Errorf("refusing to delete protected table %s", name)
		}
	}
	return nil
}

// deleteTables removes both tables in one transaction. Declaring a table first
// makes the delete succeed when it is not loaded.
func deleteTables(inetTable, bridgeTable string) int {
	body := fmt.Sprintf("table inet %[1]s\ndelete table inet %[1]s\ntable bridge %[2]s\ndelete table bridge %[2]s\n", inetTable, bridgeTable)
	if err := nftStdin([]byte(body), "-f", "-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// inspectTables lists both tables. A missing table is an empty listing, not an
// error, so a deleted ruleset is drift rather than silence.
func inspectTables(inetTable, bridgeTable string) ([]byte, error) {
	loaded, err := nft("-j", "list", "tables")
	if err != nil {
		return nil, err
	}
	var doc struct {
		NFTables []struct {
			Table struct{ Family, Name string }
		}
	}
	if err := json.Unmarshal([]byte(loaded), &doc); err != nil {
		return nil, err
	}
	haveInet, haveBridge := false, false
	for _, item := range doc.NFTables {
		if item.Table.Family == "inet" && item.Table.Name == inetTable {
			haveInet = true
		}
		if item.Table.Family == "bridge" && item.Table.Name == bridgeTable {
			haveBridge = true
		}
	}
	empty := []byte(`{"nftables":[]}`)
	inet, bridge := empty, empty
	if haveInet {
		text, err := nft("-j", "list", "table", "inet", inetTable)
		if err != nil {
			return nil, err
		}
		inet = []byte(text)
	}
	if haveBridge {
		text, err := nft("-j", "list", "table", "bridge", bridgeTable)
		if err != nil {
			return nil, err
		}
		bridge = []byte(text)
	}
	return mergeJSON(inet, bridge)
}

func observed(inetTable, bridgeTable string) ([]byte, error) {
	inet, err := nft("-j", "list", "table", "inet", inetTable)
	if err != nil {
		return nil, err
	}
	bridge, err := nft("-j", "list", "table", "bridge", bridgeTable)
	if err != nil {
		return nil, err
	}
	return mergeJSON([]byte(inet), []byte(bridge))
}

func mergeJSON(parts ...[]byte) ([]byte, error) {
	var rules []json.RawMessage
	for _, part := range parts {
		var doc struct {
			NFTables []json.RawMessage `json:"nftables"`
		}
		if err := json.Unmarshal(part, &doc); err != nil {
			return nil, err
		}
		rules = append(rules, doc.NFTables...)
	}
	return json.Marshal(map[string]any{"nftables": rules})
}

func policyFileOK(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("policy %s is writable by group or other", path)
	}
	stat, ok := owner(info)
	if !ok || stat != 0 {
		return fmt.Errorf("policy %s is not owned by root", path)
	}
	return nil
}

func nft(args ...string) (string, error) {
	bin := os.Getenv("AIC_NFT")
	if bin == "" {
		bin = "nft"
	}
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("nft %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

func nftStdin(body []byte, args ...string) error {
	bin := os.Getenv("AIC_NFT")
	if bin == "" {
		bin = "nft"
	}
	cmd := exec.Command(bin, append([]string{}, args...)...)
	cmd.Stdin = bytes.NewReader(body)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("nft %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return nil
}
