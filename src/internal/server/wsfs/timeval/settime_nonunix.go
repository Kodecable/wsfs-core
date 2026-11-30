//go:build !unix

package timeval

import (
	"os"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

func setPathTimes(path string, atime, mtime wsfsprotocol.Timespec) error {
	return os.Chtimes(path,
		time.Unix(atime.Seconds, atime.Nanoseconds),
		time.Unix(mtime.Seconds, mtime.Nanoseconds))
}
