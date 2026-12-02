//go:build windows || unix

package mount

import (
	"io"
	"strings"
	"testing"
)

func TestNoCacheConflictsWithStructTimeout(t *testing.T) {
	MountCmd.SetOut(io.Discard)
	MountCmd.SetErr(io.Discard)
	MountCmd.SetArgs([]string{
		"--no-cache", "--struct-timeout", "10",
		"wsfs://example.invalid/", t.TempDir(),
	})
	err := MountCmd.Execute()
	if err == nil {
		t.Fatal("expected --no-cache with --struct-timeout to fail")
	}
	for _, name := range []string{"no-cache", "struct-timeout"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("error should name %q: %v", name, err)
		}
	}
}
