package systemd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// CgroupRoot is the cgroup v2 mount the daemon reads. It is not a pool size.
const CgroupRoot = "/sys/fs/cgroup"

// ErrCgroupMissing means the container cgroup directory is not there yet.
var ErrCgroupMissing = fmt.Errorf("cgroup is not present")

// Snapshot is one read of a container cgroup and its ancestors up to platform.slice.
type Snapshot struct {
	MemoryMax   int64
	CPUMillis   int64
	PidsMax     int64
	SwapMax     int64
	Unlimited   bool
	Controllers map[string]bool
	SubtreeOK   bool
	Ancestors   []string
}

// ParseCgroupRelative returns the cgroup path relative to the cgroup root
// from one /proc/<pid>/cgroup file. A cgroup v2 process has a single 0:: line.
func ParseCgroupRelative(text string) (string, error) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		path := strings.TrimPrefix(strings.TrimPrefix(line, "0::"), "/")
		if path == "" {
			return "", ErrCgroupMissing
		}
		return path, nil
	}
	return "", ErrCgroupMissing
}

// CgroupRelative reads /proc/<pid>/cgroup and returns the path under the cgroup root.
func CgroupRelative(pid int) (string, error) {
	if pid <= 0 {
		return "", ErrCgroupMissing
	}
	text, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", err
	}
	return ParseCgroupRelative(string(text))
}

// ReadCgroup reads the limit files for rel, which is relative to root.
// The walk stops at platform.slice. A missing leaf directory is ErrCgroupMissing.
func ReadCgroup(root, rel string) (Snapshot, error) {
	root = filepath.Clean(root)
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" || strings.Contains(rel, "..") {
		return Snapshot{}, fmt.Errorf("cgroup path %q is invalid", rel)
	}
	leaf := filepath.Clean(filepath.Join(root, rel))
	if leaf != root && !strings.HasPrefix(leaf, root+string(os.PathSeparator)) {
		return Snapshot{}, fmt.Errorf("cgroup path escapes %s", root)
	}
	info, err := os.Stat(leaf)
	if err != nil {
		if os.IsNotExist(err) {
			return Snapshot{}, ErrCgroupMissing
		}
		return Snapshot{}, err
	}
	if !info.IsDir() {
		return Snapshot{}, fmt.Errorf("cgroup path %s is not a directory", leaf)
	}
	snap := Snapshot{Controllers: map[string]bool{}}
	var memoryMissing, cpuMissing, pidsMissing bool
	snap.MemoryMax, snap.Unlimited, memoryMissing, err = readOptionalLimit(filepath.Join(leaf, "memory.max"))
	if err != nil {
		return Snapshot{}, err
	}
	var cpuUnlimited bool
	snap.CPUMillis, cpuUnlimited, cpuMissing, err = readOptionalCPU(filepath.Join(leaf, "cpu.max"))
	if err != nil {
		return Snapshot{}, err
	}
	snap.Unlimited = snap.Unlimited || cpuUnlimited
	var pidsUnlimited bool
	snap.PidsMax, pidsUnlimited, pidsMissing, err = readOptionalLimit(filepath.Join(leaf, "pids.max"))
	if err != nil {
		return Snapshot{}, err
	}
	snap.Unlimited = snap.Unlimited || pidsUnlimited
	var swapUnlimited, swapMissing bool
	snap.SwapMax, swapUnlimited, swapMissing, err = readOptionalLimit(filepath.Join(leaf, "memory.swap.max"))
	if err != nil {
		return Snapshot{}, err
	}
	snap.Unlimited = snap.Unlimited || swapUnlimited
	snap.Controllers, err = readControllers(filepath.Join(leaf, "cgroup.controllers"))
	if err != nil {
		if !os.IsNotExist(err) {
			return Snapshot{}, err
		}
		snap.Controllers = map[string]bool{}
	}
	// A directory without the controller file is a missing controller, not a
	// cgroup that has not been created yet. The caller writes a failed verdict.
	if memoryMissing {
		snap.Controllers["memory"] = false
	}
	if cpuMissing {
		snap.Controllers["cpu"] = false
	}
	if pidsMissing {
		snap.Controllers["pids"] = false
	}
	if swapMissing {
		snap.Unlimited = true
	}
	snap.Ancestors, snap.SubtreeOK = walkAncestors(root, leaf)
	return snap, nil
}

func readOptionalLimit(path string) (int64, bool, bool, error) {
	value, unlimited, err := readLimit(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, true, nil
		}
		return 0, false, false, err
	}
	return value, unlimited, false, nil
}

func readOptionalCPU(path string) (int64, bool, bool, error) {
	value, unlimited, err := readCPU(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, true, nil
		}
		return 0, false, false, err
	}
	return value, unlimited, false, nil
}

func walkAncestors(root, leaf string) ([]string, bool) {
	var names []string
	ok := true
	dir := filepath.Dir(leaf)
	for {
		if dir == root || !strings.HasPrefix(dir, root) {
			return names, false
		}
		name := filepath.Base(dir)
		names = append(names, name)
		enabled, err := readControllers(filepath.Join(dir, "cgroup.subtree_control"))
		if err != nil || !hasControllers(enabled) {
			ok = false
		}
		if name == PlatformSlice {
			return names, ok
		}
		next := filepath.Dir(dir)
		if next == dir {
			return names, false
		}
		dir = next
	}
}

func hasControllers(set map[string]bool) bool {
	return set["cpu"] && set["memory"] && set["pids"]
}

func readControllers(path string) (map[string]bool, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, field := range strings.Fields(string(text)) {
		set[field] = true
	}
	return set, nil
}

func readLimit(path string) (int64, bool, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return 0, false, err
	}
	field := strings.TrimSpace(string(text))
	if field == "max" {
		return 0, true, nil
	}
	n, err := strconv.ParseInt(field, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", path, err)
	}
	return n, false, nil
}

func readCPU(path string) (int64, bool, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return 0, false, err
	}
	fields := strings.Fields(string(text))
	// cgroup v2 writes an unlimited quota as "max" or "max <period>".
	if len(fields) > 0 && fields[0] == "max" {
		return 0, true, nil
	}
	if len(fields) != 2 {
		return 0, false, fmt.Errorf("%s: want quota and period", path)
	}
	quota, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", path, err)
	}
	period, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || period <= 0 {
		return 0, false, fmt.Errorf("%s: invalid period", path)
	}
	if quota < 0 || (quota*1000)%period != 0 {
		return 0, true, nil
	}
	return quota * 1000 / period, false, nil
}
