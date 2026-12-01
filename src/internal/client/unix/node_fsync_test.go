//go:build unix

package unix

import (
	"context"
	"testing"
)

// A directory fsync arrives with a directory stream handle, not a server fd.
func TestFsyncIgnoresNonFileHandle(t *testing.T) {
	n := &fsNode{}
	if errno := n.Fsync(context.Background(), "directory-stream", 0); errno != 0 {
		t.Fatalf("Fsync on a directory handle = %v, want success", errno)
	}
	if errno := n.Fsync(context.Background(), nil, 0); errno != 0 {
		t.Fatalf("Fsync on a nil handle = %v, want success", errno)
	}
}
