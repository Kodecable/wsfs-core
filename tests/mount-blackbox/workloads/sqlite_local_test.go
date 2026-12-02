//go:build linux && cgo

package workloads

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wsfs-core-mount-blackbox/harness"
)

// The sqlite workload runs against ordinary local paths, which exercises the
// actors, the counting and the verification without a mount.
func TestSqliteContendLocal(t *testing.T) {
	dir := t.TempDir()
	env := &harness.WorkloadEnv{
		Name:       "sqlite_contend",
		Root:       dir,
		BackendDir: dir,
		LogsDir:    dir,
		LogPath:    filepath.Join(dir, "workload.log"),
		Mounts: []harness.Mount{
			{Index: 0, Dir: dir},
			{Index: 1, Dir: dir},
		},
		SQLiteDuration: 3 * time.Second,
	}
	if err := (sqliteContend{}).Run(context.Background(), env); err != nil {
		raw, _ := os.ReadFile(env.LogPath)
		t.Fatalf("%v\nlog:\n%s", err, raw)
	}
}
