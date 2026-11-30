//go:build !unix

package timeval

import (
	"errors"

	"wsfs-core/internal/share/wsfsprotocol"
)

// SetFDTimes is not implemented on this platform; callers fall back to
// SetPathTimes when they have a path.
func SetFDTimes(fd int, atime, mtime *wsfsprotocol.Timespec) error {
	return errors.New("setting file times by file descriptor is not supported")
}
