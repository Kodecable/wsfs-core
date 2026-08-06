//go:build linux

package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCreateBtrfsImageReplacesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "storage.btrfs.img")
	if err := os.WriteFile(path, []byte("stale image"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := createBtrfsImage(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != advancedBtrfsImageSize {
		t.Fatalf("image size = %d, want %d", info.Size(), advancedBtrfsImageSize)
	}
}
