//go:build unix && !linux

package unix

import (
	"context"

	fusefs "github.com/hanwen/go-fuse/v3/fs"
)

// Record locks are only served on Linux; elsewhere the release hooks are
// no-ops and the lock requests themselves are already refused by the server.
func (n *fsNode) releaseFlushedOwner(_ context.Context, _ fusefs.FileHandle) {}

func (n *fsNode) releaseClosedFD(_ fusefs.FileHandle) {}
