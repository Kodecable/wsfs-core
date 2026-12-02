//go:build unix

package unix

import (
	"hash/maphash"
	"time"
	"wsfs-core/internal/client/session"
	"wsfs-core/internal/util"

	fusefs "github.com/hanwen/go-fuse/v3/fs"
)

const fsBlockSize = 4096
const fsFileNameLen = 255

var inodeHashSeed = maphash.MakeSeed()

type fileSystem struct {
	session *session.Session

	mountpoint string
	fsIds      util.FsIds

	structTimeout   time.Duration
	negativeTimeout time.Duration
	// directIO makes Open and Create return FOPEN_DIRECT_IO so that reads and
	// writes bypass the kernel page cache.
	directIO bool
}

func NewFS(sesseion *session.Session, fsIds util.FsIds,
	mountpoint string, structTimeout, negativeTimeout time.Duration, directIO bool) *fileSystem {
	return &fileSystem{
		session:         sesseion,
		mountpoint:      mountpoint,
		fsIds:           fsIds,
		structTimeout:   structTimeout,
		negativeTimeout: negativeTimeout,
		directIO:        directIO,
	}
}

func (r *fileSystem) NewNode() fusefs.InodeEmbedder {
	return &fsNode{fsdata: r}
}
