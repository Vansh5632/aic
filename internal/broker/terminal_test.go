package broker

import (
	"strings"
	"testing"
)

func TestTerminalExecCreateRefusesEmptyUser(t *testing.T) {
	_, err := terminalCreateOptions(TerminalSpec{ContainerID: "c", Argv: []string{"/bin/sh"}, GraceMs: 1, MaxMessageBytes: 8, Rows: 24, Cols: 80})
	if err == nil || !strings.Contains(err.Error(), "user") {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalExecCreateSetsTtyFalse(t *testing.T) {
	opts, err := terminalCreateOptions(TerminalSpec{
		ContainerID: "c", User: "65534:65534", Argv: []string{"/bin/sh"},
		GraceMs: 1, MaxMessageBytes: 8, Rows: 24, Cols: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	if opts.TTY {
		t.Fatal("tty must be false")
	}
	if !opts.AttachStdin || !opts.AttachStdout || !opts.AttachStderr {
		t.Fatal("stdio must be attached")
	}
	if opts.Privileged {
		t.Fatal("privileged must be false")
	}
}

func TestTerminalExecCreateDoesNotSetConsoleSize(t *testing.T) {
	opts, err := terminalCreateOptions(TerminalSpec{
		ContainerID: "c", User: "65534:65534", Argv: []string{"/bin/sh"},
		GraceMs: 1, MaxMessageBytes: 8, Rows: 24, Cols: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	if opts.ConsoleSize.Height != 0 || opts.ConsoleSize.Width != 0 {
		t.Fatalf("console size %+v", opts.ConsoleSize)
	}
}

func TestFR23TerminalExecCmdIsLauncherTerminal(t *testing.T) {
	opts, err := terminalCreateOptions(TerminalSpec{
		ContainerID: "c", User: "65534:65534", Argv: []string{"/bin/sh"},
		GraceMs: 5, MaxMessageBytes: 64, Rows: 24, Cols: 80, Term: "xterm",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Cmd) < 2 || opts.Cmd[0] != "/aic-launcher" || opts.Cmd[1] != "terminal" {
		t.Fatalf("cmd %v", opts.Cmd)
	}
	joined := strings.Join(opts.Cmd, " ")
	if strings.Contains(joined, "aic-sidecar") || strings.Contains(joined, "/run/aic-sidecar") {
		t.Fatalf("sidecar path in cmd %v", opts.Cmd)
	}
	if opts.User != "65534:65534" {
		t.Fatalf("user %q", opts.User)
	}
}
