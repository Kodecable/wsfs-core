//go:build linux

package wsfs

import (
	"os"
	"path/filepath"
	"testing"

	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"
)

func lockInfo(typ uint8, start, size uint64) wsfsprotocol.FileLockInfo {
	return wsfsprotocol.FileLockInfo{
		Type:   typ,
		Whence: wsfsprotocol.WHENCE_SET,
		Start:  start,
		Size:   size,
		Domain: wsfsprotocol.LOCK_DOMAIN_POSIX_OFD,
	}
}

func TestLockHandlesShareOneOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f1, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close()
	f2, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()

	s := &session{}
	defer s.clearLockHandles()

	k1, h1, err := s.acquireLockHandle(int(f1.Fd()), 11)
	if err != nil {
		t.Fatalf("handle for owner 11: %v", err)
	}
	k2, h2, err := s.acquireLockHandle(int(f2.Fd()), 11)
	if err != nil {
		t.Fatalf("handle for owner 11 via second fd: %v", err)
	}
	if k1 != k2 || h1 != h2 {
		t.Fatalf("same owner got different handles: %v %v", h1, h2)
	}
	_, hOther, err := s.acquireLockHandle(int(f1.Fd()), 22)
	if err != nil {
		t.Fatalf("handle for owner 22: %v", err)
	}
	if hOther == h1 {
		t.Fatal("different owners share a handle")
	}

	if err := ofdlock.SetLock(h1.fd, lockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 10), false); err != nil {
		t.Fatalf("owner 11 lock: %v", err)
	}
	// The same owner, reached through the other client fd, does not conflict
	// with itself and replaces the range.
	if err := ofdlock.SetLock(h2.fd, lockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 10), false); err != nil {
		t.Fatalf("same owner relock: %v", err)
	}
	// Another owner does conflict.
	if err := ofdlock.SetLock(hOther.fd, lockInfo(wsfsprotocol.FILELOCK_READLOCK, 0, 10), false); !ofdlock.IsConflict(err) {
		t.Fatalf("other owner lock = %v, want a conflict", err)
	}
	// A query on the owner's own handle ignores its locks.
	self, err := ofdlock.GetLock(h1.fd, lockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 10))
	if err != nil {
		t.Fatalf("self query: %v", err)
	}
	if self.Type != wsfsprotocol.FILELOCK_UNLOCK {
		t.Fatalf("self query reported own lock: %+v", self)
	}
	other, err := ofdlock.GetLock(hOther.fd, lockInfo(wsfsprotocol.FILELOCK_READLOCK, 0, 10))
	if err != nil {
		t.Fatalf("query from other owner: %v", err)
	}
	if other.Type != wsfsprotocol.FILELOCK_WRITELOCK {
		t.Fatalf("other owner query = %+v, want a write lock", other)
	}
}

func TestFlockIsSeparateDomain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	other, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	if err := setFlock(int(f.Fd()), wsfsprotocol.FILELOCK_WRITELOCK, false); err != nil {
		t.Fatalf("flock exclusive: %v", err)
	}
	// A flock from another description conflicts.
	if err := setFlock(int(other.Fd()), wsfsprotocol.FILELOCK_READLOCK, false); !ofdlock.IsConflict(err) {
		t.Fatalf("conflicting flock = %v, want a conflict", err)
	}

	// The POSIX_OFD domain does not interact with the flock domain.
	s := &session{}
	defer s.clearLockHandles()
	_, h, err := s.acquireLockHandle(int(f.Fd()), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := ofdlock.SetLock(h.fd, lockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 0), false); err != nil {
		t.Fatalf("record lock next to a flock: %v", err)
	}

	if err := setFlock(int(f.Fd()), wsfsprotocol.FILELOCK_UNLOCK, false); err != nil {
		t.Fatalf("unlock flock: %v", err)
	}
	if err := setFlock(int(other.Fd()), wsfsprotocol.FILELOCK_READLOCK, false); err != nil {
		t.Fatalf("flock after unlock: %v", err)
	}
}
