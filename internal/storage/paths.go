package storage

import (
	"fmt"
	"path"
	"strings"
)

// ReservedTargets are mount destinations a workload must not receive.
var ReservedTargets = []string{
	"/",
	"/run/platform",
	"/aic-launcher",
	"/proc",
	"/sys",
	"/dev",
	"/etc",
	"/usr",
	"/bin",
	"/sbin",
	"/lib",
	"/lib64",
	"/var/run",
}

// ValidTarget accepts an absolute cleaned path that is not reserved.
func ValidTarget(target string) error {
	if target == "" || !strings.HasPrefix(target, "/") || strings.Contains(target, "\x00") {
		return fmt.Errorf("mount target %q", target)
	}
	if path.Clean(target) != target || strings.Contains(target, "..") {
		return fmt.Errorf("mount target %q", target)
	}
	for _, reserved := range ReservedTargets {
		if target == reserved {
			return fmt.Errorf("reserved mount target %s", target)
		}
	}
	return nil
}

// TargetsOverlap reports whether two absolute targets are the same path or one contains the other.
func TargetsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// RootsOverlap reports whether the two directories are the same path or one contains the other.
func RootsOverlap(a, b string) bool {
	a = path.Clean(a)
	b = path.Clean(b)
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}
