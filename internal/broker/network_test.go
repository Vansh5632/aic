package broker

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moby/moby/api/types/network"
)

func TestWorkloadNetworkFR75(t *testing.T) {
	mode, err := workloadNetwork("")
	if err != nil || mode != "none" {
		t.Fatalf("offline %s %v", mode, err)
	}
	if _, err := workloadNetwork("host"); err == nil {
		t.Fatal("host networking was accepted")
	}
	if _, err := workloadNetwork(ControlNetworkName); err == nil {
		t.Fatal("workload joined the control network")
	}
	mode, err = workloadNetwork("aic-net")
	if err != nil || string(mode) != "aic-net" {
		t.Fatalf("named network %s %v", mode, err)
	}
}

func TestFR71IPv4IPAMSubnetsSkipIPv6(t *testing.T) {
	got := ipv4IPAMSubnets([]network.IPAMConfig{
		{Subnet: netip.MustParsePrefix("10.210.0.0/26")},
		{Subnet: netip.MustParsePrefix("fd00::/64")},
		{},
	})
	if len(got) != 1 || got[0] != "10.210.0.0/26" {
		t.Fatalf("subnets %v", got)
	}
}

func TestNetworkDoubleOutcomes(t *testing.T) {
	ctx := t.Context()
	spec := NetworkSpec{Name: "n", ProjectID: "p", ResourceID: "r", Generation: "1", OperationID: "op", Subnet: "10.210.0.0/26", Bridge: "br", Timeout: time.Second}
	unknown := &NetworkDouble{Mode: "unknown"}
	if _, err := unknown.CreateNetwork(ctx, spec); err != ErrUnknown {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := unknown.InspectNetwork(ctx, "unknown-n"); err != ErrUnknown {
		t.Fatal("unknown inspect reported a definite outcome")
	}
	conflict := &NetworkDouble{Mode: "conflict"}
	if _, err := conflict.CreateNetwork(ctx, spec); err != ErrNetworkConflict {
		t.Fatalf("conflict: %v", err)
	}
	refuse := &NetworkDouble{Mode: "refuse"}
	if _, err := refuse.CreateNetwork(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := refuse.CreateNetwork(ctx, spec); err != ErrRefuseRepeat {
		t.Fatalf("repeat: %v", err)
	}
	if err := (&NetworkDouble{}).RemoveNetwork(ctx, "missing", 0); err == nil {
		t.Fatal("remove without a timeout was accepted")
	}
	listed := &NetworkDouble{}
	if _, err := listed.CreateNetwork(ctx, spec); err != nil {
		t.Fatal(err)
	}
	ipam, err := listed.ListNetworkIPAM(ctx)
	if err != nil || len(ipam) != 1 || ipam[0].Subnet != spec.Subnet {
		t.Fatalf("ipam %+v %v", ipam, err)
	}
	if _, err := unknown.ListNetworkIPAM(ctx); err != ErrUnknown {
		t.Fatalf("unknown ipam: %v", err)
	}
}

func TestFindVeth(t *testing.T) {
	root := t.TempDir()
	bridge := "br0"
	if err := os.MkdirAll(filepath.Join(root, bridge, "brif", "veth0"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec, err := EncodeFDB("02:00:00:00:00:99", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, bridge, "brforward"), rec, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, bridge, "brif", "veth0", "port_no"), []byte("0x2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := findVeth(root, bridge, "02:00:00:00:00:99")
	if err != nil || got != "veth0" {
		t.Fatalf("veth %s %v", got, err)
	}
}
