package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteServerConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.toml")
	storagePath := filepath.Join(t.TempDir(), "backend")

	if err := writeServerConfig(configPath, storagePath, 24567); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	config := string(content)
	for _, want := range []string{
		`Address = "127.0.0.1:24567"`,
		`AllowedXAttrPrefix = ["user.wsfs_test."]`,
		"Enable = true\nReadOnly = false\nStorage = \"main\"",
		`Path = "` + storagePath + `"`,
	} {
		if !strings.Contains(config, want) {
			t.Errorf("generated config does not contain %q:\n%s", want, config)
		}
	}
}
