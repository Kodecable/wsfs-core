//go:build unix

package timeval

import (
	"io/fs"
	"os"
	"syscall"
)

// StatFD returns the metadata of an open file descriptor. The descriptor is
// duplicated before it is wrapped in an os.File so that the wrapper's
// finalizer can never close the caller's descriptor.
func StatFD(fd int) (fs.FileInfo, Times, error) {
	dup, err := syscall.Dup(fd)
	if err != nil {
		return nil, Times{}, err
	}
	f := os.NewFile(uintptr(dup), "")
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, Times{}, err
	}
	return fi, timesFromFileInfo(fi), nil
}
