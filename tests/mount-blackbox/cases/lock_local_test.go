//go:build linux

package cases

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain lets the test binary play a lock actor when a case starts it with
// the actor environment variable set.
func TestMain(m *testing.M) {
	if handled, code := RunLockActorFromEnv(); handled {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// TestLockMatrixLocal runs the deterministic matrix against a plain local file.
// The expected results are the local POSIX/OFD/flock semantics, so this test
// validates the plan and the actor independently of the mount.
func TestLockMatrixLocal(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("lock matrix target"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runLockMatrix(target, filepath.Join(dir, "work")); err != nil {
		t.Fatal(err)
	}
}

// TestLockContentionLocal runs the three contention phases against local
// files. The counters are read from the files themselves.
func TestLockContentionLocal(t *testing.T) {
	dir := t.TempDir()
	recordFile := filepath.Join(dir, "record")
	flockFile := filepath.Join(dir, "flock")
	crossFile := filepath.Join(dir, "cross")
	err := runLockContention(contentionTargets{
		WorkDir:       filepath.Join(dir, "work"),
		RecordFile:    recordFile,
		RecordCounter: recordFile,
		FlockFile:     flockFile,
		FlockCounter:  flockFile,
		CrossFile:     crossFile,
	})
	if err != nil {
		t.Fatal(err)
	}
}
