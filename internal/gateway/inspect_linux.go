//go:build linux

package gateway

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// KernelInspector reads loopback sockets and fences a gateway process.
type KernelInspector struct {
	ProcRoot string
	Kill     func(pid int) error
}

func (k KernelInspector) root() string {
	if k.ProcRoot == "" {
		return "/proc"
	}
	return k.ProcRoot
}

// ListenerBound reports whether uid owns a LISTEN socket on 127.0.0.1:port.
func (k KernelInspector) ListenerBound(port int, uid uint32) (bool, error) {
	rows, err := k.tcpRows()
	if err != nil {
		return false, err
	}
	want := fmt.Sprintf("0100007F:%04X", port)
	for _, row := range rows {
		if row.local == want && row.state == "0A" && row.uid == uid {
			return true, nil
		}
	}
	return false, nil
}

// PortOccupied reports whether any process listens on 127.0.0.1:port.
func (k KernelInspector) PortOccupied(port int) (bool, error) {
	rows, err := k.tcpRows()
	if err != nil {
		return false, err
	}
	want := fmt.Sprintf("0100007F:%04X", port)
	for _, row := range rows {
		if row.local == want && row.state == "0A" {
			return true, nil
		}
	}
	return false, nil
}

// ConnectionsRemain reports whether uid still has a TCP socket for port.
func (k KernelInspector) ConnectionsRemain(port int, uid uint32) (bool, error) {
	rows, err := k.tcpRows()
	if err != nil {
		return false, err
	}
	hexPort := fmt.Sprintf("%04X", port)
	for _, row := range rows {
		if row.uid != uid {
			continue
		}
		if strings.HasSuffix(row.local, ":"+hexPort) || strings.HasSuffix(row.remote, ":"+hexPort) {
			return true, nil
		}
	}
	return false, nil
}

// Fence kills pid and reports whether that process is gone.
func (k KernelInspector) Fence(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("gateway pid is missing")
	}
	kill := k.Kill
	if kill == nil {
		kill = func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }
	}
	if err := kill(pid); err != nil && !os.IsNotExist(err) {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := os.Stat(filepath.Join(k.root(), strconv.Itoa(pid)))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gateway pid %d is still present", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type tcpRow struct {
	local  string
	remote string
	state  string
	uid    uint32
}

func (k KernelInspector) tcpRows() ([]tcpRow, error) {
	file, err := os.Open(filepath.Join(k.root(), "net/tcp"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var rows []tcpRow
	scan := bufio.NewScanner(file)
	if scan.Scan() {
		// header
	}
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 8 {
			continue
		}
		uid, err := strconv.ParseUint(fields[7], 10, 32)
		if err != nil {
			continue
		}
		rows = append(rows, tcpRow{local: fields[1], remote: fields[2], state: fields[3], uid: uint32(uid)})
	}
	return rows, scan.Err()
}
