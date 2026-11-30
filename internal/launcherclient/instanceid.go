package launcherclient

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ErrInstanceChanged means a later Hello presented a different launcher process.
// Launch must not be sent. The stored id stays the first one observed.
var ErrInstanceChanged = errors.New("launcher instance changed; attempt is unknown")

// ErrLauncherUnreachable means the container is gone or attach failed.
// Launch must not create a replacement.
var ErrLauncherUnreachable = errors.New("attempt unknown: launcher is unreachable")

// InstanceID is the launcher process identity from ADR-0010.
// It is 16 bytes, encoded as 32 lowercase hex characters.
type InstanceID struct {
	b [16]byte
}

// ParseInstanceID accepts only the canonical 32-character lowercase hex form.
func ParseInstanceID(text string) (InstanceID, error) {
	text = strings.TrimSpace(text)
	if len(text) != 32 || !isLowerHex(text) {
		return InstanceID{}, fmt.Errorf("launcher instance id must be 32 lowercase hex characters")
	}
	var id InstanceID
	if _, err := hex.Decode(id.b[:], []byte(text)); err != nil {
		return InstanceID{}, fmt.Errorf("launcher instance id must be 32 lowercase hex characters")
	}
	return id, nil
}

// String is the canonical encoding.
func (id InstanceID) String() string {
	return hex.EncodeToString(id.b[:])
}

// Equal compares the 16 bytes.
func (id InstanceID) Equal(other InstanceID) bool {
	return id.b == other.b
}

// RejectChanged refuses Launch when a previous observation names a different process.
// A missing previous observation is the first Hello and is allowed.
func RejectChanged(hasStored bool, stored, observed InstanceID) error {
	if hasStored && !stored.Equal(observed) {
		return ErrInstanceChanged
	}
	return nil
}

func isLowerHex(text string) bool {
	for i := 0; i < len(text); i++ {
		c := text[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
