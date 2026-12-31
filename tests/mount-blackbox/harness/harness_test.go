package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteServerConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.toml")
	storagePath := filepath.Join(t.TempDir(), "backend")

	if err := writeServerConfig(configPath, storagePath, 24567, true); err != nil {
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

func TestWriteServerConfigWithoutXAttr(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.toml")
	storagePath := filepath.Join(t.TempDir(), "backend")

	if err := writeServerConfig(configPath, storagePath, 24567, false); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), testXAttrPrefix) {
		t.Fatalf("default test server unexpectedly enables xattrs:\n%s", content)
	}
}

func TestNewRunnerBinaries(t *testing.T) {
	for _, tt := range []struct {
		name           string
		cfg            Config
		server, client string
	}{
		{"shared", Config{WsfsBin: "both"}, "both", "both"},
		{"server override", Config{WsfsBin: "both", ServerBin: "server"}, "server", "both"},
		{"client override", Config{WsfsBin: "both", ClientBin: "client"}, "both", "client"},
		{"split", Config{ServerBin: "server", ClientBin: "client"}, "server", "client"},
		{"endpoint", Config{Endpoint: "wsfs://example.test/", ClientBin: "client"}, "", "client"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.WorkRoot = t.TempDir()
			runner, err := NewRunner(tt.cfg)
			if err != nil {
				t.Fatal(err)
			}
			if cfg := runner.cfg; cfg.ServerBin != tt.server || cfg.ClientBin != tt.client {
				t.Fatalf("server/client = %q/%q, want %q/%q", cfg.ServerBin, cfg.ClientBin, tt.server, tt.client)
			}
		})
	}
}

func TestNewRunnerEndpointRootValidation(t *testing.T) {
	workRoot := t.TempDir()
	for _, root := range []string{".", "..", "../outside", "/absolute"} {
		_, err := NewRunner(Config{WsfsBin: "wsfs", WorkRoot: workRoot, Endpoint: "wsfs://example.test/", EndpointRoot: root})
		if err == nil {
			t.Errorf("NewRunner accepted endpoint root %q", root)
		}
	}

	runner, err := NewRunner(Config{WsfsBin: "wsfs", WorkRoot: workRoot, Endpoint: "wsfs://example.test/", EndpointRoot: "reserved/test-root"})
	if err != nil {
		t.Fatal(err)
	}
	if runner.cfg.EndpointRoot != filepath.Join("reserved", "test-root") {
		t.Fatalf("endpoint root = %q", runner.cfg.EndpointRoot)
	}
}

func TestNewRunnerRejectsAdvancedEndpoint(t *testing.T) {
	_, err := NewRunner(Config{
		WsfsBin:  "wsfs",
		WorkRoot: t.TempDir(),
		Endpoint: "wsfs://example.test/",
		Advanced: true,
		SudoPath: "sudo",
	})
	if err == nil || !strings.Contains(err.Error(), "--advanced") {
		t.Fatalf("NewRunner error = %v, want advanced endpoint rejection", err)
	}
}

func TestRunCasePreservesAdvancedStorageAfterEarlyFailure(t *testing.T) {
	storage := &recordingStorage{root: t.TempDir()}
	runner := &Runner{
		cfg:      Config{WorkRoot: t.TempDir(), Advanced: true},
		platform: failingPlatform{},
		storage:  storage,
		prepared: true,
	}

	result := runner.RunCase(context.Background(), noopCase{})
	if result.Err == nil {
		t.Fatal("RunCase unexpectedly succeeded")
	}
	if !runner.hadFailures {
		t.Fatal("RunCase did not record an early failure")
	}
	if err := runner.Close(); err != nil {
		t.Fatal(err)
	}
	if !storage.preserve {
		t.Fatal("advanced storage was not preserved after an early failure")
	}
}

type failingPlatform struct{}

func (failingPlatform) PrepareEnv(*Env) error {
	return errors.New("prepare mount env failed")
}

func (failingPlatform) WaitMountReady(context.Context, *Env, *Process) error {
	return errors.New("wait mount ready failed")
}

func (failingPlatform) Unmount(*Env) error { return nil }

type recordingStorage struct {
	root     string
	preserve bool
}

func (s *recordingStorage) Prepare() error { return nil }

func (s *recordingStorage) CaseDir(name string) (string, error) {
	return filepath.Join(s.root, name), nil
}

func (s *recordingStorage) Close(preserve bool) error {
	s.preserve = preserve
	return nil
}

func (s *recordingStorage) ArtifactDir() string { return s.root }

type noopCase struct{}

func (noopCase) Name() string                              { return "early_failure" }
func (noopCase) MountOptions() MountOptions                { return MountOptions{} }
func (noopCase) RequiresAdvanced() bool                    { return false }
func (noopCase) Setup(context.Context, *Env) error         { return nil }
func (noopCase) Run(context.Context, *Env) error           { return nil }
func (noopCase) Verify(context.Context, *Env) error        { return nil }
func (noopCase) VerifyStorage(context.Context, *Env) error { return nil }
