//go:build linux

package unix

import (
	"runtime"
	"syscall"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

// FUSE forwards the Linux UAPI O_LARGEFILE bit even on ABIs where the
// userspace constant is zero. Keep these inputs independent of the converter.
func TestOpenFlagFromSysLinux(t *testing.T) {
	var largeFile int
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le":
		largeFile = 1 << 13
	case "arm", "arm64":
		largeFile = 1 << 17
	case "ppc64", "ppc64le":
		largeFile = 1 << 16
	default:
		largeFile = 1 << 15 // asm-generic/fcntl.h
	}

	const fmodeExec = 0x20 // __FMODE_EXEC from do_open_execat
	for _, tc := range []struct {
		name  string
		flags int
		want  uint32
	}{
		{"largefile", unix.O_RDONLY | largeFile, wsfsprotocol.O_RDONLY},
		{"exec", unix.O_RDONLY | largeFile | fmodeExec, wsfsprotocol.O_RDONLY},
		{"cloexec", unix.O_RDONLY | unix.O_CLOEXEC, wsfsprotocol.O_RDONLY},
		{"direct", unix.O_RDONLY | largeFile | unix.O_DIRECT, wsfsprotocol.O_DIRECT},
		{"nofollow", unix.O_RDONLY | largeFile | unix.O_NOFOLLOW, wsfsprotocol.O_NOFOLLOW},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := OpenFlagFromSys(tc.flags); !ok || got != tc.want {
				t.Fatalf("OpenFlagFromSys(%#x) = (%#x, %v), want (%#x, true)", tc.flags, got, ok, tc.want)
			}
		})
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
