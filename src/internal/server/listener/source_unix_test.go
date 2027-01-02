//go:build unix

package listener

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"wsfs-core/internal/server/config"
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

func TestUnixSourceDoesNotRemovePreexistingNonSocket(t *testing.T) {
	t.Run("regular file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "occupied.sock")
		if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
			t.Fatalf("create occupied path: %v", err)
		}

		if source, err := newNetworkSource(Target{Network: "unix", Address: path}); err == nil {
			_ = source.Close()
			t.Fatal("created Unix source over an existing regular file")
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
	})

	t.Run("symlink to socket", func(t *testing.T) {
		dir := t.TempDir()
		realPath := filepath.Join(dir, "real.sock")
		linkPath := filepath.Join(dir, "link.sock")

		raw, err := net.Listen("unix", realPath)
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				t.Skipf("sandbox does not permit creating sockets: %v", err)
			}
			t.Fatalf("create target socket: %v", err)
		}
		raw.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = raw.Close()

		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Fatalf("create symlink: %v", err)
		}

		if source, err := newNetworkSource(Target{Network: "unix", Address: linkPath}); err == nil {
			_ = source.Close()
			t.Fatal("created Unix source over a symlink")
		}
		if info, err := os.Lstat(linkPath); err != nil {
			t.Fatalf("lstat symlink: %v", err)
		} else if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink was replaced: mode = %v", info.Mode())
		}
		if _, err := os.Lstat(realPath); err != nil {
			t.Fatalf("symlink target disappeared: %v", err)
		}
	})
}

func TestUnixSourceRemovesPreexistingStaleSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stale.sock")
	raw, err := net.Listen("unix", path)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("sandbox does not permit creating sockets: %v", err)
		}
		t.Fatalf("create stale socket: %v", err)
	}
	raw.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := raw.Close(); err != nil {
		t.Fatalf("close stale socket: %v", err)
	}

	source, err := newNetworkSource(Target{Network: "unix", Address: path})
	if err != nil {
		t.Fatalf("create Unix source over stale socket: %v", err)
	}
	defer func() {
		if err := source.Close(); err != nil {
			t.Errorf("close Unix source: %v", err)
		}
	}()

	ln, err := source.NewListener()
	if err != nil {
		t.Fatalf("create listener: %v", err)
	}
	defer ln.Close()

	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("dial rebound socket: %v", err)
	}
	_ = conn.Close()
}

func TestUnixSourceReplacesPreexistingSocketWithoutProbing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "active.sock")
	first, err := net.Listen("unix", path)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("sandbox does not permit creating sockets: %v", err)
		}
		t.Fatalf("create first socket: %v", err)
	}
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	defer first.Close()

	beforeInfo, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat first socket: %v", err)
	}

	source, err := newNetworkSource(Target{Network: "unix", Address: path})
	if err != nil {
		t.Fatalf("create Unix source over existing socket: %v", err)
	}
	defer source.Close()

	afterInfo, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat replacement socket: %v", err)
	}
	if os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("existing socket was not replaced")
	}
}

func TestReloadRejectsSameFilesystemUnixPathDifferentSpelling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wsfs.sock")
	altPath := dir + "/./wsfs.sock"

	controller := NewController(http.NotFoundHandler(), nil)
	if err := controller.Start(Target{Network: "unix", Address: path}, config.TLS{}); err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("sandbox does not permit creating sockets: %v", err)
		}
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = controller.Shutdown(context.Background()) })

	beforeInfo, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat active socket: %v", err)
	}

	applied := false
	committed, err := controller.Reload(
		Target{Network: "unix", Address: altPath},
		config.TLS{},
		func() { applied = true },
	)
	if err == nil {
		t.Fatal("reload unexpectedly accepted different spelling of active unix socket")
	}
	if committed || applied {
		t.Fatalf("failed reload result = committed %v, applied %v; want both false", committed, applied)
	}

	afterInfo, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("active socket disappeared after rejected reload: %v", err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("active socket was replaced during rejected reload")
	}
}
