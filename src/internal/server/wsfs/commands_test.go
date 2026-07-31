package wsfs

import (
	"os"
	"path/filepath"
	"testing"
	"wsfs-core/internal/share/wsfsprotocol"
)

func TestAppendPrefetchTargetUsesSerializedMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	var directory, file os.DirEntry
	for _, entry := range entries {
		switch entry.Name() {
		case "directory":
			directory = entry
		case "file":
			file = entry
		}
	}
	if directory == nil || file == nil {
		t.Fatal("missing test directory entries")
	}
	if !directory.IsDir() || file.IsDir() {
		t.Fatal("unexpected test directory entry types")
	}

	// The directory was downgraded while serializing ROOT, so it must not
	// receive a prefetch section even though the source DirEntry is a directory.
	targets := appendPrefetchTarget(nil, directory, wsfsprotocol.Dirent{})
	if len(targets) != 0 {
		t.Fatalf("got %d targets after downgraded directory, want 0", len(targets))
	}

	// Conversely, a ROOT entry presented as a directory must be selected even
	// when the source DirEntry itself is not marked as one.
	targets = appendPrefetchTarget(nil, file, wsfsprotocol.Dirent{Mode: uint32(os.ModeDir)})
	if len(targets) != 1 || targets[0].Name() != "file" {
		t.Fatalf("got targets %#v, want file", targets)
	}
}
