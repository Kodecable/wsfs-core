//go:build !aix && !dragonfly && !linux && !openbsd && !solaris && !darwin && !freebsd && !netbsd

package util

import (
	"io/fs"
	"time"
)

// CTime returns the file status change time when available.
func CTime(fi fs.FileInfo) (time.Time, bool) {
	return time.Time{}, false
}
