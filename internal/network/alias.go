package network

import (
	"fmt"
	"strings"
)

var reservedAliases = map[string]bool{
	"localhost": true, "host": true, "gateway": true, "docker": true,
	"broker": true, "supervisor": true, "control-plane": true,
}

// Normalize checks the ADR-0008 section 5 alias grammar and returns the
// lowercase name. Docker container names, hostnames, and short IDs are
// rejected by the caller when they collide; this function rejects the
// reserved words and the platform- prefix.
func Normalize(name string) (string, error) {
	alias := strings.ToLower(name)
	if alias != name {
		return "", fmt.Errorf("alias %q is not lowercase", name)
	}
	if len(alias) < 1 || len(alias) > 63 {
		return "", fmt.Errorf("alias length must be 1 to 63")
	}
	if alias[0] < 'a' || alias[0] > 'z' {
		return "", fmt.Errorf("alias must start with a letter")
	}
	last := alias[len(alias)-1]
	if (last < 'a' || last > 'z') && (last < '0' || last > '9') {
		return "", fmt.Errorf("alias must end alphanumeric")
	}
	for _, r := range alias {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return "", fmt.Errorf("alias %q has a character outside the DNS label grammar", name)
		}
	}
	if reservedAliases[alias] || strings.HasPrefix(alias, "platform-") {
		return "", fmt.Errorf("alias %q is reserved", name)
	}
	return alias, nil
}
