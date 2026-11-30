//go:build darwin || dragonfly || freebsd || netbsd || openbsd || solaris || zos

package timeval

import (
	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

func setPathTimes(path string, atime, mtime wsfsprotocol.Timespec) error {
	at, err := unixTimespecs(atime)
	if err != nil {
		return err
	}
	mt, err := unixTimespecs(mtime)
	if err != nil {
		return err
	}
	return unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{at[0], mt[0]}, 0)
}

func setFDTimes(fd int, atime, mtime wsfsprotocol.Timespec) error {
	at, err := unixTimevals(atime)
	if err != nil {
		return err
	}
	mt, err := unixTimevals(mtime)
	if err != nil {
		return err
	}
	return unix.Futimes(fd, []unix.Timeval{at[0], mt[0]})
}
