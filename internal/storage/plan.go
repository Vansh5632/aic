package storage

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
)

// PlanEntry is one bind the broker will create.
type PlanEntry struct {
	BindingID   string
	ResourceID  string
	Source      string
	Destination string
	ReadOnly    bool
	PayloadDev  int64
	PayloadIno  int64
}

// Plan is the committed mount intent for one runtime generation.
type Plan struct {
	Hash    []byte
	Entries []PlanEntry
}

func planHash(entries []PlanEntry) []byte {
	var b strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&b, "%s\x00%s\x00%s\x00%t\n", entry.Destination, entry.ResourceID, entry.BindingID, entry.ReadOnly)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return sum[:]
}

func payloadPath(root, resourceID string) string {
	return filepath.Join(root, "resources", resourceID, "payload")
}
