//go:build linux

package unix

import (
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// execve() opens the binary with __FMODE_EXEC (0x20) in f_flags, which FUSE
// forwards. Executing a file from the mount must not fail with ENOTSUP.
func TestOpenFlagAcceptsExecFlags(t *testing.T) {
	flags := unix.O_RDONLY | unix.O_CLOEXEC
	if unsafe.Sizeof(uintptr(0)) == 8 && unix.O_LARGEFILE == 0 {
		flags |= 0x8000 // amd64 kernel side O_LARGEFILE
	}
	flags |= 0x20 // __FMODE_EXEC

	if _, ok := OpenFlagFromSys(flags); !ok {
		t.Fatalf("exec open flags %#x rejected", flags)
	}
}

func TestOpenFlagRejectsUnknownBits(t *testing.T) {
	if _, ok := OpenFlagFromSys(unix.O_RDONLY | unix.O_ASYNC); ok {
		t.Fatal("unknown flag bit accepted")
	}
}

func TestOpenFlagErrno(t *testing.T) {
	if got := openFlagErrno(uint32(unix.O_WRONLY | unix.O_RDWR)); got != syscall.EINVAL {
		t.Fatalf("invalid access mode errno = %v, want EINVAL", got)
	}
	if got := openFlagErrno(uint32(unix.O_RDONLY | unix.O_WRONLY | unix.O_RDWR)); got != syscall.EINVAL {
		t.Fatalf("invalid access mode errno = %v, want EINVAL", got)
	}
	if got := openFlagErrno(uint32(unix.O_RDONLY | unix.O_ASYNC)); got != syscall.ENOTSUP {
		t.Fatalf("unsupported flag errno = %v, want ENOTSUP", got)
	}
}
