package broker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVG04SavedEndpointNeedsTheSameIndexAndBridge(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"aicbr01", "veth1"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "veth1", "ifindex"), []byte("41\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../aicbr01", filepath.Join(root, "veth1", "master")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		bridge, name string
		index        int
		want         bool
	}{
		{"aicbr01", "veth1", 41, true},
		{"aicbr01", "veth1", 42, false},
		{"aicbr02", "veth1", 41, false},
		{"aicbr01", "veth9", 41, false},
		{"aicbr01", "../veth1", 41, false},
	} {
		got, err := portMatches(root, c.bridge, c.name, c.index)
		if err != nil || got != c.want {
			t.Errorf("%+v got %v %v", c, got, err)
		}
	}
}
