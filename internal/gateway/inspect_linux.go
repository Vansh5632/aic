//go:build linux

package gateway

import (
	"bufio"
	"errors"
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

// ConnectionsRemain reports whether uid still has a TCP connection on port. The
// LISTEN socket is not one: the listener is retained while routes are replaced,
// and ListenerBound reports it.
func (k KernelInspector) ConnectionsRemain(port int, uid uint32) (bool, error) {
	rows, err := k.tcpRows()
	if err != nil {
		return false, err
	}
	hexPort := fmt.Sprintf("%04X", port)
	for _, row := range rows {
		if row.uid != uid || row.state == "0A" {
			continue
		}
		if strings.HasSuffix(row.local, ":"+hexPort) || strings.HasSuffix(row.remote, ":"+hexPort) {
			return true, nil
		}
	}
	return false, nil
}

// Fence kills pid only when it still names the authenticated gateway process.
func (k KernelInspector) Fence(pid int, uid uint32, startTime uint64) error {
	if pid <= 0 {
		return fmt.Errorf("gateway pid is missing")
	}
	gone, err := k.processGone(pid)
	if err != nil {
		return err
	}
	if gone {
		return nil
	}
	match, err := k.identityMatch(pid, uid, startTime)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !match {
		return fmt.Errorf("gateway pid %d identity does not match", pid)
	}
	kill := k.Kill
	if kill == nil {
		kill = func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }
	}
	if err := kill(pid); err != nil && !processAlreadyGone(err) {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		gone, err := k.processGone(pid)
		if err != nil {
			return err
		}
		if gone {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gateway pid %d is still present", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func processAlreadyGone(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, syscall.ESRCH)
}

func (k KernelInspector) processGone(pid int) (bool, error) {
	_, err := os.Stat(filepath.Join(k.root(), strconv.Itoa(pid)))
	if os.IsNotExist(err) {
		return true, nil
	}
	return false, err
}

func (k KernelInspector) identityMatch(pid int, uid uint32, startTime uint64) (bool, error) {
	gotUID, err := k.processUID(pid)
	if err != nil {
		return false, err
	}
	gotStart, err := k.processStartTime(pid)
	if err != nil {
		return false, err
	}
	return gotUID == uid && startTime > 0 && gotStart == startTime, nil
}

func (k KernelInspector) processUID(pid int) (uint32, error) {
	body, err := os.ReadFile(filepath.Join(k.root(), strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, fmt.Errorf("gateway pid %d uid is missing", pid)
		}
		parsed, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			return 0, err
		}
		return uint32(parsed), nil
	}
	return 0, fmt.Errorf("gateway pid %d uid is missing", pid)
}

func (k KernelInspector) processStartTime(pid int) (uint64, error) {
	return readProcessStartTime(k.root(), pid)
}

func readProcessStartTime(procRoot string, pid int) (uint64, error) {
	if procRoot == "" {
		procRoot = "/proc"
	}
	body, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}
	text := string(body)
	end := strings.LastIndex(text, ")")
	if end < 0 || end+2 >= len(text) {
		return 0, fmt.Errorf("gateway pid %d stat is malformed", pid)
	}
	fields := strings.Fields(text[end+2:])
	if len(fields) < 20 {
		return 0, fmt.Errorf("gateway pid %d stat is short", pid)
	}
	return strconv.ParseUint(fields[19], 10, 64)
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
