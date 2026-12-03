//go:build linux && (386 || arm || mips || mipsle || ppc)

package timeval

import (
	"path/filepath"
	"strconv"
	"unsafe"

	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

type kernelTimespec64 struct {
	Sec  int64
	Nsec int64
}

func setPathTimes(path string, atime, mtime wsfsprotocol.Timespec, followSymlink bool) error {
	flags := 0
	if !followSymlink {
		flags = unix.AT_SYMLINK_NOFOLLOW
	}
	return utimensatTime64(unix.AT_FDCWD, path, atime, mtime, flags)
}

func setFDTimes(fd int, atime, mtime wsfsprotocol.Timespec) error {
	return utimensatTime64(unix.AT_FDCWD, filepath.Join("/proc/self/fd", strconv.Itoa(fd)), atime, mtime, 0)
}

// utimensatTime64 calls utimensat with 64-bit timestamps so that times beyond
// 2038 work on 32-bit systems.
func utimensatTime64(dirfd int, path string, atime, mtime wsfsprotocol.Timespec, flags int) error {
	if !ValidNsec(atime.Nanoseconds) || !ValidNsec(mtime.Nanoseconds) {
		return unix.EINVAL
	}
	times := [2]kernelTimespec64{
		{Sec: atime.Seconds, Nsec: atime.Nanoseconds},
		{Sec: mtime.Seconds, Nsec: mtime.Nanoseconds},
	}
	pathp, err := unix.BytePtrFromString(path)
	if err != nil {
		return err
	}
	_, _, errno := unix.Syscall6(
		unix.SYS_UTIMENSAT_TIME64,
		uintptr(dirfd),
		uintptr(unsafe.Pointer(pathp)),
		uintptr(unsafe.Pointer(&times[0])),
		uintptr(flags),
		0,
		0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}
