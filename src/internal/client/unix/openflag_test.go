//go:build linux

package unix

import (
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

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
