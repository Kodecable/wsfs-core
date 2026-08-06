//go:build linux

package cases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadBackendRangeRejectsShortFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "short.bin")
	if err := os.WriteFile(path, []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := readBackendRange(path, 2, 8)
	if err == nil || !strings.Contains(err.Error(), "too short") {
		t.Fatalf("readBackendRange error = %v, want short-file error", err)
	}
}
