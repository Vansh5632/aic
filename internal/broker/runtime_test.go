package broker

import (
	"strings"
	"testing"
)

func TestRuntimeLabelsCarryIdentity(t *testing.T) {
	labels := runtimeLabels(RuntimeSpec{
		EnvironmentID: "env", ProjectID: "proj", Generation: 3, RuntimeID: "rt",
	})
	if labels[LabelEnvironment] != "env" || labels[LabelGeneration] != "3" || labels[LabelRuntime] != "rt" {
		t.Fatalf("labels %#v", labels)
	}
}

func TestFR88RuntimeDropsNetworkAdminCapabilities(t *testing.T) {
	host := runtimeHostConfig(RuntimeSpec{
		LauncherPath: "/usr/local/bin/aic-launcher", CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
	})
	got := map[string]bool{}
	for _, cap := range host.CapDrop {
		got[cap] = true
	}
	for _, cap := range []string{"NET_ADMIN", "NET_RAW", "SYS_ADMIN"} {
		if !got[cap] {
			t.Fatalf("missing %s in %#v", cap, host.CapDrop)
		}
	}
	if host.Privileged {
		t.Fatal("privileged runtime")
	}
	if host.NetworkMode != "none" {
		t.Fatalf("network %s", host.NetworkMode)
	}
	for _, bind := range host.Binds {
		if strings.Contains(bind, "docker.sock") {
			t.Fatalf("docker socket bind %s", bind)
		}
	}
	found := false
	for _, opt := range host.SecurityOpt {
		if opt == "no-new-privileges:true" {
			found = true
		}
	}
	if !found {
		t.Fatalf("security options %#v", host.SecurityOpt)
	}
}
