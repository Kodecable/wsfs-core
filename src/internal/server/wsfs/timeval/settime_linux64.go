//go:build linux && !(386 || arm || mips || mipsle || ppc)

package timeval

import (
	"path/filepath"
	"strconv"

	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

func setPathTimes(path string, atime, mtime wsfsprotocol.Timespec, followSymlink bool) error {
	times, err := timespecPair(atime, mtime)
	if err != nil {
		return err
	}
	flags := 0
	if !followSymlink {
		flags = unix.AT_SYMLINK_NOFOLLOW
	}
	return unix.UtimesNanoAt(unix.AT_FDCWD, path, times, flags)
}

func setFDTimes(fd int, atime, mtime wsfsprotocol.Timespec) error {
	return setPathTimes(filepath.Join("/proc/self/fd", strconv.Itoa(fd)), atime, mtime, true)
}

func timespecPair(atime, mtime wsfsprotocol.Timespec) ([]unix.Timespec, error) {
	at, err := unixTimespecs(atime)
	if err != nil {
		return nil, err
	}
	mt, err := unixTimespecs(mtime)
	if err != nil {
		return nil, err
	}
	return []unix.Timespec{at[0], mt[0]}, nil
}
