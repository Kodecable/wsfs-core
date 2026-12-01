//go:build linux

package unix

import (
	"os"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// FUSE reports the id of the thread that issued the request in the request
// header, while F_GETLK must report the process id of the lock owner. The test
// runs on a locked OS thread; whether that thread is the main one or a runtime
// thread, its thread group must be the test process.
func TestProcessIDResolvesThreadGroup(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	tid := uint32(unix.Gettid())
	if got, want := processID(tid), uint32(os.Getpid()); got != want {
		t.Fatalf("processID(%d) = %d, want %d", tid, got, want)
	}
}
