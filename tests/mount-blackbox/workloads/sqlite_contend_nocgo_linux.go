//go:build linux && !cgo

package workloads

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"wsfs-core-mount-blackbox/harness"
)

const (
	sqliteActorEnv     = "WSFS_SQLITE_ACTOR"
	sqliteActorDBEnv   = "WSFS_SQLITE_DB"
	sqliteActorInstEnv = "WSFS_SQLITE_INSTANCE"
	sqliteActorEndEnv  = "WSFS_SQLITE_DEADLINE"
)

func init() {
	All = append(All, sqliteContend{})
}

// sqliteContend is only implemented when cgo is available: the workload needs
// a real SQLite library, not the sqlite3 command line tool.
type sqliteContend struct{}

func (sqliteContend) MountOptions() harness.MountOptions {
	return harness.MountOptions{CacheMode: harness.MountCacheNone}
}
func (sqliteContend) Name() string       { return "sqlite_contend" }
func (sqliteContend) MountCount() int    { return 2 }
func (sqliteContend) Requires() []string { return nil }
func (sqliteContend) Timeout() time.Duration {
	return 5 * time.Minute
}

func (sqliteContend) Run(context.Context, *harness.WorkloadEnv) error {
	return errors.New("sqlite_contend requires a cgo-enabled build (CGO_ENABLED=1)")
}

func RunSQLiteActorFromEnv() (bool, int) {
	if os.Getenv(sqliteActorEnv) == "" {
		return false, 0
	}
	fmt.Fprintln(os.Stderr, "sqlite_contend: this binary was built without cgo")
	return true, 1
}
