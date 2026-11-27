// Package buildinfo holds the version strings stamped into binaries at link time.
package buildinfo

// Version and Commit are set with -ldflags -X. The defaults are used by
// builds that do not pass those flags.
var (
	Version = "dev"
	Commit  = "unknown"
)
