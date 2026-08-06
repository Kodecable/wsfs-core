//go:build freebsd

package reflink

import (
	"syscall"
	"unsafe"
)

// FreeBSD copy_file_range(2) syscall 569 (verified against FreeBSD 15.1
// sys/kern/syscalls.master) with the COPY_FILE_RANGE_CLONE flag (0x00800000,
// FreeBSD 15.1 sys/unistd.h) requires block cloning and fails with EOPNOTSUPP
// if the file system cannot do it. Neither the syscall number nor the flag
// is present in the Go standard library as of Go 1.26.5, nor in x/sys as of
// v0.47.0.
const (
	sysCopyFileRange   = 569
	copyFileRangeClone = 0x00800000
)

func CloneFileRange(dstFD int, srcFD int, dstOffset uint64, srcOffset uint64, size uint64) error {
	if size == 0 {
		// Whole-file clone: copy_file_range with len 0 copies nothing, so
		// the source size is needed.
		var st syscall.Stat_t
		if err := syscall.Fstat(srcFD, &st); err != nil {
			return err
		}
		size = uint64(st.Size)
	}

	srcOff := int64(srcOffset)
	dstOff := int64(dstOffset)
	_, _, errno := syscall.Syscall6(sysCopyFileRange,
		uintptr(srcFD), uintptr(unsafe.Pointer(&srcOff)),
		uintptr(dstFD), uintptr(unsafe.Pointer(&dstOff)),
		uintptr(size), copyFileRangeClone)
	if errno != 0 {
		return errno
	}
	return nil
}
