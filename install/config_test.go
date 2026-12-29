package install

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRequiredAicdFlagsMatchWrapperAndTemplate(t *testing.T) {
	root := repoRoot(t)
	required := requiredAicdFlags(t, filepath.Join(root, "cmd/aicd/main.go"))
	wrapper := readFile(t, filepath.Join(root, "install/aicd-start"))
	common := readFile(t, filepath.Join(root, "install/common.sh"))
	template := readFile(t, filepath.Join(root, "install/aicd.env"))
	for _, flag := range required {
		key := flagToKey(flag)
		if !strings.Contains(wrapper, "--"+flag) && !strings.Contains(common, key) {
			t.Errorf("wrapper is missing required flag %s", flag)
		}
		if !strings.Contains(common, key) {
			t.Errorf("common.sh is missing required key %s for flag %s", key, flag)
		}
		if !regexp.MustCompile(`(?m)^` + key + `=`).MatchString(template) {
			t.Errorf("template is missing required key %s for flag %s", key, flag)
		}
	}
}

func TestGatewayFlagsMatchWrapperAndTemplate(t *testing.T) {
	root := repoRoot(t)
	wrapper := readFile(t, filepath.Join(root, "install/aic-gateway-start"))
	template := readFile(t, filepath.Join(root, "install/gateway.env"))
	for _, flag := range []string{"control-socket", "connect-timeout", "idle-timeout", "buffer-bytes"} {
		if !strings.Contains(wrapper, "--"+flag) {
			t.Errorf("gateway wrapper is missing --%s", flag)
		}
		key := flagToKey(flag)
		if !regexp.MustCompile(`(?m)^` + key + `=`).MatchString(template) {
			t.Errorf("gateway template is missing %s", key)
		}
	}
}

func TestTemplatesHaveNoLabValues(t *testing.T) {
	root := repoRoot(t)
	for _, name := range []string{"install/aicd.env", "install/gateway.env"} {
		body := readFile(t, filepath.Join(root, name))
		for _, lab := range []string{"10s", "15s", "5s", "20000", "29999", "17452", "65534", "10.210.0.0/16", "debian:bookworm-slim"} {
			if strings.Contains(body, lab) {
				t.Errorf("%s contains lab value %s", name, lab)
			}
		}
	}
}

func requiredAicdFlags(t *testing.T, path string) []string {
	t.Helper()
	body := readFile(t, path)
	start := strings.Index(body, "requireFlags(")
	if start < 0 {
		t.Fatal("requireFlags not found")
	}
	end := strings.Index(body[start:], "); err != nil")
	if end < 0 {
		t.Fatal("requireFlags end not found")
	}
	block := body[start : start+end]
	re := regexp.MustCompile(`"([a-z0-9-]+)"`)
	var flags []string
	for _, match := range re.FindAllStringSubmatch(block, -1) {
		flags = append(flags, match[1])
	}
	if len(flags) == 0 {
		t.Fatal("no required flags found")
	}
	return flags
}

func flagToKey(flag string) string {
	return strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
