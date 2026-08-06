//go:build freebsd

package renameat2

import (
	"syscall"
	"unsafe"
	"wsfs-core/internal/share/wsfsunixconv"
)

// FreeBSD syscall 602 (renameat2), verified against FreeBSD 15.1
// sys/kern/syscalls.master. Not present in the Go standard library syscall
// table as of Go 1.26.5, nor in x/sys as of v0.47.0.
const sysRenameat2 = 602

func Renameat2(fd1 int, path1 string, fd2 int, path2 string, flag uint32) error {
	if flag & ^wsfsunixconv.AcceptedWSFSRenameFlags != 0 {
		return syscall.ENOTSUP
	}

	var unixFlag uint32
	for protocolFlag, platformFlag := range wsfsunixconv.RenameFlagToUnix {
		if flag&protocolFlag != 0 {
			unixFlag |= platformFlag
		}
	}

	p1, err := syscall.BytePtrFromString(path1)
	if err != nil {
		return err
	}
	p2, err := syscall.BytePtrFromString(path2)
	if err != nil {
		return err
	}

	_, _, errno := syscall.Syscall6(sysRenameat2,
		uintptr(fd1), uintptr(unsafe.Pointer(p1)),
		uintptr(fd2), uintptr(unsafe.Pointer(p2)),
		uintptr(unixFlag), 0)
	if errno != 0 {
		return errno
	}
	return nil
}
