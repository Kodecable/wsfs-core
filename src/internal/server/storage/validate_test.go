package storage

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestValidateUsername(t *testing.T) {
	for _, valid := range []string{"alice", "user@example.com", "用户1", "a b"} {
		if err := ValidateUsername(valid); err != nil {
			t.Errorf("ValidateUsername(%q) = %v, want nil", valid, err)
		}
	}

	if err := ValidateUsername(""); !errors.Is(err, ErrEmptyUsername) {
		t.Errorf("ValidateUsername(\"\") = %v, want %v", err, ErrEmptyUsername)
	}
	for _, invalid := range []string{"a\nb", "a\rb", "a\tb", "a\x00b", "a\x7fb"} {
		if err := ValidateUsername(invalid); !errors.Is(err, ErrInvalidUsername) {
			t.Errorf("ValidateUsername(%q) = %v, want %v", invalid, err, ErrInvalidUsername)
		}
	}
}

func TestValidateStoragePath(t *testing.T) {
	if err := ValidateStoragePath(""); !errors.Is(err, ErrEmptyStoragePath) {
		t.Errorf("ValidateStoragePath(\"\") = %v, want %v", err, ErrEmptyStoragePath)
	}
	if err := ValidateStoragePath("/tmp/a\x00b"); !errors.Is(err, ErrStoragePathNullByte) {
		t.Errorf("ValidateStoragePath(null) = %v, want %v", err, ErrStoragePathNullByte)
	}
	if err := ValidateStoragePath("relative/path"); err != nil {
		t.Errorf("ValidateStoragePath(relative) = %v, want nil", err)
	}
}

func TestValidateAbsStoragePath(t *testing.T) {
	dir := t.TempDir()
	if err := ValidateAbsStoragePath(dir); err != nil {
		t.Errorf("ValidateAbsStoragePath(%q) = %v, want nil", dir, err)
	}
	if err := ValidateAbsStoragePath(string(filepath.Separator)); err != nil {
		t.Errorf("ValidateAbsStoragePath(root) = %v, want nil", err)
	}
	if err := ValidateAbsStoragePath(""); !errors.Is(err, ErrEmptyStoragePath) {
		t.Errorf("ValidateAbsStoragePath(\"\") = %v, want %v", err, ErrEmptyStoragePath)
	}
	if err := ValidateAbsStoragePath("relative/path"); !errors.Is(err, ErrStoragePathNotAbs) {
		t.Errorf("ValidateAbsStoragePath(relative) = %v, want %v", err, ErrStoragePathNotAbs)
	}
	if err := ValidateAbsStoragePath(filepath.Join(dir, "a") + string(filepath.Separator) + ".." + string(filepath.Separator) + "b"); !errors.Is(err, ErrStoragePathParentRef) {
		t.Errorf("ValidateAbsStoragePath(parent ref) = %v, want %v", err, ErrStoragePathParentRef)
	}
}
