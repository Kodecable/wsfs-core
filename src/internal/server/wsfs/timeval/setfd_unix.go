//go:build unix

package timeval

import (
	"wsfs-core/internal/share/wsfsprotocol"
)

// SetFDTimes updates the access and/or modification time of the open file fd.
// A nil timestamp leaves that value unchanged.
func SetFDTimes(fd int, atime, mtime *wsfsprotocol.Timespec) error {
	if atime == nil && mtime == nil {
		return nil
	}
	if atime == nil || mtime == nil {
		cur, err := fstatTimes(fd)
		if err != nil {
			return err
		}
		atime, mtime = fillMissingTimes(cur, atime, mtime)
	}
	return setFDTimes(fd, *atime, *mtime)
}
