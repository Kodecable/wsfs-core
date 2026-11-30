package serve

import (
	"os"
	"testing"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/listener"
)

func TestTakeActivatedSource(t *testing.T) {
	t.Run("non-systemd without files", func(t *testing.T) {
		source, err := takeActivatedSource(config.Listener{Network: "unix", Address: "/run/wsfs.sock"}, nil)
		if err != nil {
			t.Fatalf("take activation files: %v", err)
		}
		if source != nil {
			t.Fatal("unexpected activation source")
		}
	})

	t.Run("non-systemd rejects and closes files", func(t *testing.T) {
		file := testActivationFile(t, "api")
		_, err := takeActivatedSource(config.Listener{Network: "tcp", Address: ":20001"}, []*os.File{file})
		if err == nil {
			t.Fatal("unexpectedly accepted activation file")
		}
		assertFileClosed(t, file)
	})

	t.Run("systemd requires exactly one file", func(t *testing.T) {
		first := testActivationFile(t, "api")
		second := testActivationFile(t, "admin")
		_, err := takeActivatedSource(
			config.Listener{Network: listener.SystemdSocketNetwork},
			[]*os.File{first, second},
		)
		if err == nil {
			t.Fatal("unexpectedly accepted multiple activation files")
		}
		assertFileClosed(t, first)
		assertFileClosed(t, second)
	})

	t.Run("configured name must match", func(t *testing.T) {
		file := testActivationFile(t, "api")
		_, err := takeActivatedSource(
			config.Listener{Network: listener.SystemdSocketNetwork, Address: "admin"},
			[]*os.File{file},
		)
		if err == nil {
			t.Fatal("unexpectedly accepted a differently named activation file")
		}
		assertFileClosed(t, file)
	})

	t.Run("empty name accepts sole file", func(t *testing.T) {
		file := testActivationFile(t, "api")
		source, err := takeActivatedSource(
			config.Listener{Network: listener.SystemdSocketNetwork},
			[]*os.File{file},
		)
		if err != nil {
			t.Fatalf("take activation file: %v", err)
		}
		if source == nil {
			t.Fatal("activation source is nil")
		}
		if _, err := file.Stat(); err != nil {
			t.Fatalf("accepted file was closed: %v", err)
		}
		if err := source.Close(); err != nil {
			t.Fatalf("close activation source: %v", err)
		}
		assertFileClosed(t, file)
	})

	t.Run("matching name accepts sole file", func(t *testing.T) {
		file := testActivationFile(t, "api")
		source, err := takeActivatedSource(
			config.Listener{Network: listener.SystemdSocketNetwork, Address: file.Name()},
			[]*os.File{file},
		)
		if err != nil {
			t.Fatalf("take activation file: %v", err)
		}
		if err := source.Close(); err != nil {
			t.Fatalf("close activation source: %v", err)
		}
	})
}

func TestConsumeActivatedListenerUnsetsEnvironment(t *testing.T) {
	t.Setenv("LISTEN_PID", "not-a-process-id")
	t.Setenv("LISTEN_FDS", "1")
	t.Setenv("LISTEN_FDNAMES", "api")

	if _, err := consumeActivatedListener(config.Listener{Network: "tcp", Address: ":20001"}); err != nil {
		t.Fatalf("consume activation environment: %v", err)
	}
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		if _, exists := os.LookupEnv(name); exists {
			t.Errorf("%s was not unset", name)
		}
	}
}

func testActivationFile(t *testing.T, name string) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), name)
	if err != nil {
		t.Fatalf("create activation file: %v", err)
	}
	return file
}

func assertFileClosed(t *testing.T, file *os.File) {
	t.Helper()
	if _, err := file.Stat(); err == nil {
		t.Fatal("activation file is still open")
	}
}
