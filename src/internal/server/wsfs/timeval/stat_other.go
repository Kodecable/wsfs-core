//go:build !linux

package timeval

import (
	"io/fs"
)

// Stat returns the file metadata and the timestamps reported by the backend.
func Stat(path string, followSymlink bool) (fs.FileInfo, Times, error) {
	fi, err := StatFallback(path, followSymlink)
	if err != nil {
		return nil, Times{}, err
	}
	return fi, timesFromFileInfo(fi), nil
}
