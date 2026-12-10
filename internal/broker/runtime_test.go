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

func TestCgroupParentIsTheSystemdSliceName(t *testing.T) {
	parent := "platform-workload-0123456789abcdef0123456789abcdef.slice"
	host := runtimeHostConfig(RuntimeSpec{
		LauncherPath: "/usr/local/bin/aic-launcher", CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
		CgroupParent: parent,
	})
	if host.CgroupParent != parent {
		t.Fatalf("parent %q", host.Resources.CgroupParent)
	}
	side := sidecarHostConfig(SidecarSpec{
		BinaryPath: "/usr/local/bin/aic-sidecar", CertDir: "/var/lib/aic/ca/runtimes/rt",
		Network: ControlNetworkName, CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
		CgroupParent: "platform-control.slice",
	}, false)
	if side.CgroupParent != "platform-control.slice" {
		t.Fatalf("sidecar parent %q", side.Resources.CgroupParent)
	}
	if err := requireCgroupParent(""); err == nil {
		t.Fatal("empty parent accepted")
	}
	if err := requireCgroupParent("platform.slice/platform-control.slice"); err == nil {
		t.Fatal("path parent accepted")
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
	}, false)
	joined := strings.Join(side.Binds, " ")
	if strings.Contains(joined, "docker.sock") || !side.ReadonlyRootfs || side.NetworkMode != ControlNetworkName {
		t.Fatalf("sidecar host %#v", side)
	}
	if labels := sidecarLabels(SidecarSpec{EnvironmentID: "env", ProjectID: "proj", Generation: 2, RuntimeID: "rt"}); labels[LabelRole] != RoleSidecar {
		t.Fatalf("sidecar labels %#v", labels)
	}
}

func TestReadOnlyBindIsPrivateAndDoesNotCreateTheTarget(t *testing.T) {
	host := runtimeHostConfig(RuntimeSpec{
		LauncherPath: "/usr/local/bin/aic-launcher", CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
		Mounts: []MountSpec{{Source: "/var/lib/aic/storage/resources/r/payload", Target: "/data", ReadOnly: true}},
	})
	if len(host.Mounts) != 1 {
		t.Fatalf("mounts %#v", host.Mounts)
	}
	got := host.Mounts[0]
	if got.Type != "bind" || got.Source == "" || got.Target != "/data" || !got.ReadOnly {
		t.Fatalf("mount %#v", got)
	}
	if got.BindOptions == nil || got.BindOptions.Propagation != "rprivate" || got.BindOptions.CreateMountpoint || !got.BindOptions.ReadOnlyForceRecursive {
		t.Fatalf("bind options %#v", got.BindOptions)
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

func TestSidecarUsesHostUserNamespaceOnlyWhenDaemonRemaps(t *testing.T) {
	spec := SidecarSpec{
		BinaryPath: "/usr/local/bin/aic-sidecar", CertDir: "/var/lib/aic/ca/runtimes/rt",
		Network: ControlNetworkName, CPUMillis: 100, MemoryBytes: 1024, Pids: 16,
	}
	plain := sidecarHostConfig(spec, false)
	if plain.UsernsMode != "" {
		t.Fatalf("userns %q", plain.UsernsMode)
	}
	remapped := sidecarHostConfig(spec, true)
	if remapped.UsernsMode != "host" {
		t.Fatalf("userns %q", remapped.UsernsMode)
	}
	if remapped.NetworkMode != ControlNetworkName || !remapped.ReadonlyRootfs {
		t.Fatalf("host %#v", remapped)
	}
}
