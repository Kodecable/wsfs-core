//go:build freebsd

package copyfilerange

import (
	"syscall"
	"unsafe"
)

// FreeBSD syscall 569 (copy_file_range), verified against FreeBSD 15.1
// sys/kern/syscalls.master. Not present in the Go standard library syscall
// table as of Go 1.26.5, nor in x/sys as of v0.47.0.
const sysCopyFileRange = 569

func CopyFileRange(rfd int, roff *int64, wfd int, woff *int64, len int, flags int) (n int, err error) {
	r, _, errno := syscall.Syscall6(sysCopyFileRange,
		uintptr(rfd), uintptr(unsafe.Pointer(roff)),
		uintptr(wfd), uintptr(unsafe.Pointer(woff)),
		uintptr(len), uintptr(flags))
	if errno != 0 {
		return 0, errno
	}
	return int(r), nil
}
