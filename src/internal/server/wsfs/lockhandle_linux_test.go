//go:build linux

package wsfs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

// One owner may reach the file through a read-only and a read-write
// descriptor; the shared lock handle must be able to carry write locks.
func TestOpenLockHandleIsReadWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()

	handle, err := openLockHandle(int(readOnly.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(handle)

	flags, err := unix.FcntlInt(uintptr(handle), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.O_ACCMODE != unix.O_RDWR {
		t.Fatalf("lock handle access mode = %d, want O_RDWR", flags&unix.O_ACCMODE)
	}
	if err := ofdlock.SetLock(handle, lockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 1), false); err != nil {
		t.Fatalf("write lock through the handle: %v", err)
	}
	if err := syscall.Flock(handle, syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
}
