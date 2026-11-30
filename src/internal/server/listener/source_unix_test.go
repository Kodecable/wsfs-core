//go:build unix

package listener

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnixSocketPathBelongsToNetworkSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wsfs.sock")
	source, err := newNetworkSource(Target{Network: "unix", Address: path})
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("sandbox does not permit creating sockets: %v", err)
		}
		t.Fatalf("create Unix source: %v", err)
	}

	generationListener, err := source.NewListener()
	if err != nil {
		_ = source.Close()
		t.Fatalf("create generation listener: %v", err)
	}
	if err := generationListener.Close(); err != nil {
		_ = source.Close()
		t.Fatalf("close generation listener: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		_ = source.Close()
		t.Fatalf("socket path disappeared before source cleanup: %v", err)
	}

	if err := source.Close(); err != nil {
		t.Fatalf("close Unix source: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket path still exists after source cleanup: %v", err)
	}
}

func TestUnixSourceDoesNotRemovePreexistingPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "occupied.sock")
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatalf("create occupied path: %v", err)
	}

	if source, err := newNetworkSource(Target{Network: "unix", Address: path}); err == nil {
		_ = source.Close()
		t.Fatal("created Unix source over an existing path")
	} else if errors.Is(err, os.ErrPermission) {
		t.Skipf("sandbox does not permit creating sockets: %v", err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read occupied path: %v", err)
	}
	if string(contents) != "not a socket" {
		t.Fatalf("occupied path contents = %q", contents)
	}
}
