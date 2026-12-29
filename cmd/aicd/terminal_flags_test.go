package main

import "testing"

func TestTerminalFlagsAreRequired(t *testing.T) {
	err := requireFlags(
		"terminal-hangup-grace",
		"terminal-max-per-environment",
		"terminal-max-message-bytes",
	)
	if err == nil {
		t.Fatal("missing terminal flags were accepted")
	}
}
