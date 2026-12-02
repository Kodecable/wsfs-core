//go:build linux

package workloads

import (
	"os"
	"testing"
)

// TestMain lets the local sqlite test re-execute the test binary as one of the
// sqlite clients, the same way the blackbox binary does in main.
func TestMain(m *testing.M) {
	if handled, code := RunSQLiteActorFromEnv(); handled {
		os.Exit(code)
	}
	os.Exit(m.Run())
}
