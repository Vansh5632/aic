package storage

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Remap is a subordinate user read from /etc/subuid and /etc/subgid.
// Enabled is false when the daemon flag is none.
type Remap struct {
	Enabled     bool
	User        string
	SubuidStart uint32
	SubuidCount uint32
	SubgidStart uint32
	SubgidCount uint32
}

// ReadSubordinate reads name:start:count for user from a subordinate id file.
func ReadSubordinate(path, user string) (uint32, uint32, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s: %w", path, err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), ":")
		if len(parts) != 3 || parts[0] != user {
			continue
		}
		start, err := strconv.ParseUint(parts[1], 10, 32)
		if err != nil {
			return 0, 0, fmt.Errorf("%s start: %w", path, err)
		}
		count, err := strconv.ParseUint(parts[2], 10, 32)
		if err != nil {
			return 0, 0, fmt.Errorf("%s count: %w", path, err)
		}
		if count == 0 {
			return 0, 0, fmt.Errorf("%s count for %s is 0", path, user)
		}
		return uint32(start), uint32(count), nil
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, err
	}
	return 0, 0, fmt.Errorf("%s has no range for %s", path, user)
}

func mapID(start, count, id uint32) (uint32, error) {
	if uint64(id) >= uint64(count) {
		return 0, fmt.Errorf("id %d is outside the subordinate range", id)
	}
	sum := uint64(start) + uint64(id)
	if sum > uint64(^uint32(0)) {
		return 0, fmt.Errorf("id %d is outside the subordinate range", id)
	}
	return uint32(sum), nil
}
