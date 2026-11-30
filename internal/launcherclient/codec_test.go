package launcherclient

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	launcherv1 "github.com/vansh5632/aic/gen/go/launcher/v1"
)

func TestGoldenHelloFrame(t *testing.T) {
	frame := &launcherv1.ClientFrame{
		SessionEpoch: 7,
		RequestId:    "req-1",
		Body: &launcherv1.ClientFrame_Hello{Hello: &launcherv1.Hello{
			ProtocolVersion: ProtocolVersion,
		}},
	}
	got, err := Encode(frame)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "..", "launcher", "tests", "golden", "hello.bin")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, got) {
		t.Fatalf("golden mismatch\n got %x\nwant %x", got, want)
	}
	var decoded Decoder
	items := decoded.Push(got)
	if len(items) != 1 || items[0].Bad {
		t.Fatalf("decode %#v", items)
	}
}

func TestDecoderResync(t *testing.T) {
	frame := &launcherv1.ClientFrame{
		SessionEpoch: 1,
		RequestId:    "r",
		Body:         &launcherv1.ClientFrame_Shutdown{Shutdown: &launcherv1.Shutdown{}},
	}
	encoded, err := Encode(frame)
	if err != nil {
		t.Fatal(err)
	}
	var dec Decoder
	items := dec.Push(append([]byte("garbage"), encoded...))
	if len(items) != 2 || !items[0].Bad || items[1].Bad {
		t.Fatalf("items %#v", items)
	}
}
