//go:build !unix

package timeval

import (
	"io/fs"
	"os"
)

// StatFD returns the metadata of an open file descriptor.
func StatFD(f *os.File) (fs.FileInfo, Times, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, Times{}, err
	}
	return fi, timesFromFileInfo(fi), nil
}
