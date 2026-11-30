package launcherclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoldenInstanceIDMatchesRust(t *testing.T) {
	path := filepath.Join("..", "..", "launcher", "tests", "golden", "instance_id.txt")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(raw))
	id, err := ParseInstanceID(text)
	if err != nil {
		t.Fatal(err)
	}
	if id.String() != text {
		t.Fatalf("canonical %q", id.String())
	}
	again, err := ParseInstanceID(id.String())
	if err != nil {
		t.Fatal(err)
	}
	if !id.Equal(again) {
		t.Fatal("reparsed id differed")
	}
}

func TestParseInstanceIDRejectsOtherForms(t *testing.T) {
	for _, text := range []string{
		"00112233445566778899AABBCCDDEEFF",
		"00112233445566778899aabbccddeef",
		"00112233445566778899aabbccddeeff00",
		"inst",
		"",
	} {
		if _, err := ParseInstanceID(text); err == nil {
			t.Fatalf("accepted %q", text)
		}
	}
}

func TestRejectChanged(t *testing.T) {
	first, err := ParseInstanceID("00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	other, err := ParseInstanceID("ffeeddccbbaa99887766554433221100")
	if err != nil {
		t.Fatal(err)
	}
	if err := RejectChanged(false, InstanceID{}, first); err != nil {
		t.Fatal(err)
	}
	if err := RejectChanged(true, first, first); err != nil {
		t.Fatal(err)
	}
	if err := RejectChanged(true, first, other); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("got %v", err)
	}
}
