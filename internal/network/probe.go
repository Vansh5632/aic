package network

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// Observation is one service probe result.
type Observation string

const (
	ObsUnbound   Observation = "UNBOUND"
	ObsStopped   Observation = "STOPPED"
	ObsStarting  Observation = "STARTING"
	ObsReachable Observation = "REACHABLE"
	ObsReady     Observation = "READY"
	ObsUnhealthy Observation = "UNHEALTHY"
	ObsUnknown   Observation = "UNKNOWN"
)

// ProbeConfig is required operator configuration. Zero values are rejected.
type ProbeConfig struct {
	Interval         time.Duration
	Timeout          time.Duration
	SuccessThreshold int
	FailureThreshold int
	Freshness        time.Duration
	Concurrency      int
	BodyLimit        int
	Identity         string
	Cgroup           string
	// Level is the cgroupv2 match level. Zero means no accept is emitted
	// and the worker does not dial. It is not a compiled default.
	Level int
}

// Validate rejects a probe configuration that would have to invent a default.
func (c ProbeConfig) Validate() error {
	if c.Interval <= 0 || c.Timeout <= 0 || c.SuccessThreshold <= 0 || c.FailureThreshold <= 0 || c.BodyLimit <= 0 || c.Concurrency <= 0 || c.Freshness <= 0 {
		return fmt.Errorf("probe interval, timeout, thresholds, freshness, concurrency, and body limit are required")
	}
	if c.Timeout > c.Interval {
		return fmt.Errorf("probe timeout is longer than the interval")
	}
	if c.Freshness < c.Interval {
		return fmt.Errorf("probe freshness is shorter than the interval")
	}
	if c.Identity != "cgroupv2" {
		return fmt.Errorf("probe identity %q is not the qualified cgroupv2 identity", c.Identity)
	}
	if !strings.HasPrefix(c.Cgroup, "/") {
		return fmt.Errorf("probe cgroup must be an absolute path")
	}
	if c.Level < 0 {
		return fmt.Errorf("probe cgroup level %d is negative", c.Level)
	}
	return nil
}

// ProbeResult is one attempt to observe a current endpoint.
type ProbeResult int

const (
	ProbeSuccess ProbeResult = iota
	ProbeFailed
	ProbeInconclusive
)

// Health is the probe observation for one current endpoint.
type Health struct {
	State    Observation
	Success  int
	Failure  int
	Sequence int64
}

// Advance applies one probe result. Below the operator threshold the previous
// state remains. An inconclusive result is UNKNOWN and clears both streaks.
func Advance(h Health, result ProbeResult, successNeed, failureNeed int) Health {
	if h.State == ObsStopped {
		return h
	}
	h.Sequence++
	switch result {
	case ProbeSuccess:
		h.Success++
		h.Failure = 0
		if successNeed > 0 && h.Success >= successNeed {
			h.State = ObsReady
		}
	case ProbeFailed:
		h.Failure++
		h.Success = 0
		if failureNeed > 0 && h.Failure >= failureNeed {
			h.State = ObsUnhealthy
		}
	default:
		h.State = ObsUnknown
		h.Success = 0
		h.Failure = 0
	}
	return h
}

// Expire marks an observation UNKNOWN when it is older than the operator
// freshness limit. A non-positive limit is not fresh.
func Expire(h Health, age, freshness time.Duration) Health {
	if freshness <= 0 || age > freshness {
		h.State = ObsUnknown
		h.Success = 0
		h.Failure = 0
		h.Sequence++
	}
	return h
}

// HTTPReady performs one HTTP GET to a numeric IPv4 address. Redirects,
// proxies, and name resolution are refused. The body is discarded after limit
// bytes.
func HTTPReady(ctx context.Context, ip string, port int, path string, limit int, status int) error {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() {
		return fmt.Errorf("readiness address must be numeric IPv4")
	}
	if port <= 0 || port > 65535 {
		return fmt.Errorf("readiness port is required")
	}
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "://") || strings.ContainsAny(path, "\r\n") {
		return fmt.Errorf("readiness path must be an absolute path")
	}
	rawURL := fmt.Sprintf("http://%s%s", net.JoinHostPort(ip, fmt.Sprintf("%d", port)), path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("redirect refused")
		},
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, int64(limit))); err != nil {
		return err
	}
	if resp.StatusCode != status {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// TCPReady opens one TCP connection to a numeric IPv4 address and closes it.
func TCPReady(ctx context.Context, ip string, port int) error {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() {
		return fmt.Errorf("readiness address must be numeric IPv4")
	}
	if port <= 0 || port > 65535 {
		return fmt.Errorf("readiness port is required")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip, fmt.Sprintf("%d", port)))
	if err != nil {
		return err
	}
	return conn.Close()
}

// CgroupMatch reports whether a cgroup file names the configured path exactly.
// A substring is not a match.
func CgroupMatch(text, path string) bool {
	if !strings.HasPrefix(path, "/") {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == path {
			return true
		}
		_, rest, ok := strings.Cut(line, "::")
		if ok && rest == path {
			return true
		}
	}
	return false
}

// cgroupPath is the absolute form of a cgroupv2 path. nftables lists the
// same path without the leading slash.
func cgroupPath(path string) string {
	if path == "" || strings.HasPrefix(path, "/") {
		return path
	}
	return "/" + path
}

// ProbeAllowed is true only when the process cgroup is exactly the operator
// path and the installed policy has a cgroupv2 accept for that path.
func ProbeAllowed(cgroupText, cgroupPath, policy string) bool {
	if !CgroupMatch(cgroupText, cgroupPath) {
		return false
	}
	want := strings.TrimPrefix(cgroupPath, "/")
	for _, line := range strings.Split(policy, "\n") {
		if strings.Contains(line, "cgroupv2") && (strings.Contains(line, cgroupPath) || strings.Contains(line, want)) && strings.Contains(line, "accept") && !strings.Contains(line, "drop") {
			return true
		}
	}
	return false
}
