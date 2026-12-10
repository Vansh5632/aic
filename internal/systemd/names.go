package systemd

import (
	"fmt"
	"regexp"
)

const (
	// PlatformSlice is the top of the platform hierarchy.
	PlatformSlice = "platform.slice"
	// ControlSlice holds aicd, sidecars, and the gateway allowance.
	ControlSlice = "platform-control.slice"
	// WorkloadSlice is the parent of every per-project workload slice.
	WorkloadSlice = "platform-workload.slice"
)

var projectIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ProjectSlice is the workload parent for one project. The id is the project's
// primary key, 32 hexadecimal characters, not the display name.
func ProjectSlice(projectID string) (string, error) {
	if !projectIDPattern.MatchString(projectID) {
		return "", fmt.Errorf("project id %q is not 32 hexadecimal characters", projectID)
	}
	return "platform-workload-" + projectID + ".slice", nil
}
