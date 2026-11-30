package main

import (
	"testing"

	"github.com/vansh5632/aic/internal/launcherclient"
)

func TestStoredInstanceIsNotReplaced(t *testing.T) {
	t.Setenv("AIC_M1_INSTANCE_DIR", t.TempDir())
	first, err := launcherclient.ParseInstanceID("00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeStoredInstance("abc123", first); err != nil {
		t.Fatal(err)
	}
	got, ok, err := readStoredInstance("abc123")
	if err != nil || !ok || !got.Equal(first) {
		t.Fatalf("stored %v ok=%v err=%v", got, ok, err)
	}
	other, err := launcherclient.ParseInstanceID("ffeeddccbbaa99887766554433221100")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeStoredInstance("abc123", other); err != nil {
		t.Fatal(err)
	}
	got, ok, err = readStoredInstance("abc123")
	if err != nil || !ok || !got.Equal(first) {
		t.Fatalf("first id was replaced: %v", got)
	}
	_, ok, err = readStoredInstance("def456")
	if err != nil || ok {
		t.Fatalf("missing file ok=%v err=%v", ok, err)
	}
}
