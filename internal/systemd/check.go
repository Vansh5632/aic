package systemd

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// Driver is the cgroup driver Docker reported.
type Driver struct {
	Name    string
	Version string
}

// Check refuses startup unless cgroup v2 is mounted, the memory, cpu, and pids
// controllers are enabled, and Docker is using the systemd cgroup driver.
// root is the cgroup mount, normally /sys/fs/cgroup. The platform slices are not
// checked here. After a reboot systemd creates the parents of aicd.service
// without the cpu controller, and EnsureParents then sets them up.
// RequireDelegation checks them after that.
func Check(root string, driver Driver) error {
	if driver.Name != "systemd" || driver.Version != "2" {
		return fmt.Errorf("docker cgroup driver %q version %q, want systemd 2", driver.Name, driver.Version)
	}
	return controllersEnabled(root)
}

// EnableDelegation turns on the cpu, memory, and pids controllers for children
// of a slice. systemd leaves subtree_control empty until a child needs it.
func EnableDelegation(dir string) error {
	subtree, err := readTokens(dir + "/cgroup.subtree_control")
	if err != nil {
		return fmt.Errorf("cgroup subtree_control in %s: %w", dir, err)
	}
	var enable []string
	for _, name := range []string{"cpu", "memory", "pids"} {
		if !subtree[name] {
			enable = append(enable, "+"+name)
		}
	}
	if len(enable) == 0 {
		return nil
	}
	f, err := os.OpenFile(dir+"/cgroup.subtree_control", os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("enable controllers in %s: %w", dir, err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(enable, " ") + "\n"); err != nil {
		return fmt.Errorf("enable controllers in %s: %w", dir, err)
	}
	return nil
}

// RequireDelegation reports a slice whose children do not receive cpu, memory, and pids.
func RequireDelegation(dir string) error {
	return controllersEnabled(dir)
}

func controllersEnabled(dir string) error {
	controllers, err := readTokens(dir + "/cgroup.controllers")
	if err != nil {
		return fmt.Errorf("cgroup v2 controllers in %s: %w", dir, err)
	}
	subtree, err := readTokens(dir + "/cgroup.subtree_control")
	if err != nil {
		return fmt.Errorf("cgroup subtree_control in %s: %w", dir, err)
	}
	for _, name := range []string{"cpu", "memory", "pids"} {
		if !controllers[name] || !subtree[name] {
			return fmt.Errorf("%s is missing the %s controller", dir, name)
		}
	}
	return nil
}

func readTokens(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]bool{}
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		for _, tok := range strings.Fields(scan.Text()) {
			out[tok] = true
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// HostMemoryBytes reads MemTotal from a /proc/meminfo file. The kernel reports kibibytes.
func HostMemoryBytes(path string) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, fmt.Errorf("meminfo %q", line)
		}
		var kib uint64
		if _, err := fmt.Sscan(fields[1], &kib); err != nil {
			return 0, err
		}
		if kib > ^uint64(0)/1024 {
			return 0, fmt.Errorf("MemTotal overflows")
		}
		return kib * 1024, nil
	}
	if err := scan.Err(); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("MemTotal missing from %s", path)
}
