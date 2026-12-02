//go:build unix

package unix

import (
	"testing"

	"github.com/hanwen/go-fuse/v3/fuse"
)

func TestOpenFuseFlagsDirectIO(t *testing.T) {
	direct := &fsNode{fsdata: &fileSystem{directIO: true}}
	if got := direct.openFuseFlags(); got != fuse.FOPEN_DIRECT_IO {
		t.Fatalf("no-cache open flags = %d, want FOPEN_DIRECT_IO", got)
	}

	cached := &fsNode{fsdata: &fileSystem{}}
	if got := cached.openFuseFlags(); got != 0 {
		t.Fatalf("cached open flags = %d, want 0", got)
	}
}
