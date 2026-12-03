//go:build !unix

package timeval

import (
	"errors"
	"os"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

func setPathTimes(path string, atime, mtime wsfsprotocol.Timespec, followSymlink bool) error {
	if !followSymlink {
		return errors.New("setting the times of a symbolic link is not supported")
	}
	return os.Chtimes(path,
		time.Unix(atime.Seconds, atime.Nanoseconds),
		time.Unix(mtime.Seconds, mtime.Nanoseconds))
}
