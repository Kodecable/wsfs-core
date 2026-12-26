package storage

import (
	"path/filepath"
	"testing"
	"wsfs-core/internal/server/config"
)

func TestContainsRespectsPathBoundary(t *testing.T) {
	st, err := NewStorage(&config.Storage{Path: t.TempDir()})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}

	inside := []string{
		st.Path,
		filepath.Join(st.Path, "file"),
		filepath.Join(st.Path, "a", "b"),
	}
	for _, p := range inside {
		if !st.Contains(p) {
			t.Errorf("Contains(%q) = false, want true", p)
		}
	}

	// A sibling that only shares a string prefix with Path is outside.
	outside := []string{
		st.Path + "2",
		st.Path + "2" + string(filepath.Separator) + "secret",
		filepath.Dir(st.Path),
	}
	for _, p := range outside {
		if st.Contains(p) {
			t.Errorf("Contains(%q) = true, want false", p)
		}
	}
}

func TestContainsRootStorage(t *testing.T) {
	st, err := NewStorage(&config.Storage{Path: string(filepath.Separator)})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}

	// Path is empty for a root storage, so build the absolute path directly.
	child := string(filepath.Separator) + filepath.Join("any", "path")
	if !st.Contains(child) {
		t.Fatalf("root storage does not contain %q", child)
	}
}

func TestNewStorageFromAbsPath(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStorageFromAbsPath(dir + string(filepath.Separator))
	if err != nil {
		t.Fatalf("NewStorageFromAbsPath: %v", err)
	}
	if st.Path != dir {
		t.Errorf("Path = %q, want %q", st.Path, dir)
	}
	if !st.Contains(filepath.Join(dir, "file")) {
		t.Errorf("Contains child = false, want true")
	}
	if st.Contains(dir + "2") {
		t.Errorf("Contains sibling prefix = true, want false")
	}

	root, err := NewStorageFromAbsPath(string(filepath.Separator))
	if err != nil {
		t.Fatalf("NewStorageFromAbsPath(root): %v", err)
	}
	if !root.Contains(string(filepath.Separator) + "any") {
		t.Errorf("root storage does not contain child")
	}
}
