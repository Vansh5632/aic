package broker

import (
	"fmt"
	"os"
	"strings"
	"syscall"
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

func TestFR23WorkloadHostConfigHasNoSidecarMaterial(t *testing.T) {
	spec := RuntimeSpec{
		LauncherPath: "/usr/local/bin/aic-launcher", CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
		EnvironmentID: "env", ProjectID: "proj", Generation: 2, RuntimeID: "rt",
	}
	host := runtimeHostConfig(spec)
	if host.NetworkMode != "none" {
		t.Fatalf("network %s", host.NetworkMode)
	}
	if len(host.Binds) != 1 || host.Binds[0] != "/usr/local/bin/aic-launcher:/aic-launcher:ro" {
		t.Fatalf("binds %#v", host.Binds)
	}
	labels := runtimeLabels(spec)
	if labels[LabelRole] != RoleWorkload {
		t.Fatalf("role %s", labels[LabelRole])
	}
	for _, bind := range host.Binds {
		if strings.Contains(bind, "sidecar") || strings.Contains(bind, "cert") {
			t.Fatalf("sidecar material in %s", bind)
		}
	}
	side := sidecarHostConfig(SidecarSpec{
		BinaryPath: "/usr/local/bin/aic-sidecar", CertDir: "/var/lib/aic/ca/runtimes/rt",
		Network: ControlNetworkName, CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
	})
	joined := strings.Join(side.Binds, " ")
	if strings.Contains(joined, "docker.sock") || !side.ReadonlyRootfs || side.NetworkMode != ControlNetworkName {
		t.Fatalf("sidecar host %#v", side)
	}
	if labels := sidecarLabels(SidecarSpec{EnvironmentID: "env", ProjectID: "proj", Generation: 2, RuntimeID: "rt"}); labels[LabelRole] != RoleSidecar {
		t.Fatalf("sidecar labels %#v", labels)
	}
}

func TestSidecarUserMatchesCertificateOwner(t *testing.T) {
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	got, err := sidecarUser(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%d:%d", stat.Uid, stat.Gid)
	if got != want {
		t.Fatalf("user %s want %s", got, want)
	}
}
