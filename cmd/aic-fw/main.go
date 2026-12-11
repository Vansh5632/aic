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
	case "boot":
		code = writeBoot(os.Args[2:])
	default:
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: aic-fw apply|inspect|quarantine|remove|retire-boot|boot")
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
	out, err := observed(*inetTable, *bridgeTable)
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
	if err := fs.Parse(args); err != nil {
		return 2
	}
	body, err := quarantineBody(*inetTable, *bridgeTable, *priority, *prefix)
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

func quarantineBody(inetTable, bridgeTable, priority, prefix string) (string, error) {
	return network.QuarantineGuard(inetTable, bridgeTable, priority, prefix, nil)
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
	if err := deleteTable("inet", *inetTable); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := deleteTable("bridge", *bridgeTable); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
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
	if err := deleteTable("inet", *inetTable); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := deleteTable("bridge", *bridgeTable); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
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

func deleteTable(family, name string) error {
	_, err := nft("delete", "table", family, name)
	if err == nil {
		return nil
	}
	text := err.Error()
	if strings.Contains(text, "does not exist") || strings.Contains(text, "No such file") {
		return nil
	}
	return err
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
