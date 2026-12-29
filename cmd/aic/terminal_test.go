package main

import (
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestTerminalCLIRestoresOnError(t *testing.T) {
	restore, err := makeRawIfTerminal(int(os.Stdin.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	restore()
	restore()
}

func TestTerminalCLIRestoresPTYAfterNormalExit(t *testing.T) {
	master, slave := openTestPTY(t)
	defer unix.Close(master)
	defer unix.Close(slave)
	before := getTermios(t, slave)
	restore, err := makeRawIfTerminal(slave)
	if err != nil {
		t.Fatal(err)
	}
	raw := getTermios(t, slave)
	if raw.Lflag&unix.ICANON != 0 {
		t.Fatal("raw mode was not applied")
	}
	restore()
	after := getTermios(t, slave)
	if after.Lflag != before.Lflag || after.Iflag != before.Iflag {
		t.Fatalf("termios not restored: before=%+v after=%+v", before, after)
	}
}

func TestTerminalCLIRestoresPTYAfterStreamError(t *testing.T) {
	master, slave := openTestPTY(t)
	defer unix.Close(master)
	defer unix.Close(slave)
	before := getTermios(t, slave)
	restore, err := makeRawIfTerminal(slave)
	if err != nil {
		t.Fatal(err)
	}
	err = func() error {
		defer restore()
		return os.ErrClosed
	}()
	if err == nil {
		t.Fatal("expected stream error")
	}
	after := getTermios(t, slave)
	if after.Lflag != before.Lflag {
		t.Fatal("termios not restored after stream error")
	}
}

func TestTerminalCLIRestoresPTYAfterSignal(t *testing.T) {
	master, slave := openTestPTY(t)
	defer unix.Close(master)
	defer unix.Close(slave)
	before := getTermios(t, slave)
	restore, err := makeRawIfTerminal(slave)
	if err != nil {
		t.Fatal(err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGUSR1)
	defer signal.Stop(sig)
	done := make(chan struct{})
	go func() {
		<-sig
		restore()
		close(done)
	}()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("signal restore timed out")
	}
	after := getTermios(t, slave)
	if after.Lflag != before.Lflag {
		t.Fatal("termios not restored after signal")
	}
}

func openTestPTY(t *testing.T) (int, int) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := unix.Open("/dev/pts/"+itoa(n), unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return master, slave
}

func getTermios(t *testing.T, fd int) *unix.Termios {
	t.Helper()
	tio, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	return tio
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
