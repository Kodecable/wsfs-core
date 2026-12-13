//go:build unix

package unix

import (
	"syscall"
	"wsfs-core/internal/client/session"

	fusefs "github.com/hanwen/go-fuse/v3/fs"
	"github.com/hanwen/go-fuse/v3/fuse"
)

// The prefetch goroutine updates Child in place. Keep a pointer to the
// original entry and wait for it before reading the prefetch result.
func lookupDirItem(items []session.DirItem, name string) *session.DirItem {
	for i := range items {
		if items[i].Name == name {
			return &items[i]
		}
	}
	return nil
}

var _ = (fusefs.DirStream)((*dirListStream)(nil))

type dirListStream struct {
	items []session.DirItem
}

func (d *dirListStream) HasNext() bool {
	return len(d.items) > 0
}

func (d *dirListStream) Next() (e fuse.DirEntry, err syscall.Errno) {
	err = syscall.Errno(0)
	e.Name = d.items[0].Name
	e.Mode = d.items[0].FI.Mode
	e.Ino = d.items[0].FI.InoHash
	d.items = d.items[1:]
	return
}

func (d *dirListStream) Close() {
}
