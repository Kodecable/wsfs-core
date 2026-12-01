//go:build linux

package ofdlock

import (
	"os"
	"path/filepath"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

func openTempFile(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Close() })
	second, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { second.Close() })
	return first, second
}

func testLock(typ uint8, start, size uint64) wsfsprotocol.FileLockInfo {
	return wsfsprotocol.FileLockInfo{
		Type:   typ,
		Whence: wsfsprotocol.WHENCE_SET,
		Start:  start,
		Size:   size,
	}
}

func TestUnlockRangeKeepsOtherRanges(t *testing.T) {
	first, second := openTempFile(t)

	if err := SetLock(int(first.Fd()), testLock(wsfsprotocol.FILELOCK_READLOCK, 0, 10), false); err != nil {
		t.Fatal(err)
	}
	if err := SetLock(int(first.Fd()), testLock(wsfsprotocol.FILELOCK_READLOCK, 100, 10), false); err != nil {
		t.Fatal(err)
	}
	if err := SetLock(int(first.Fd()), testLock(wsfsprotocol.FILELOCK_UNLOCK, 0, 10), false); err != nil {
		t.Fatal(err)
	}

	err := SetLock(int(second.Fd()), testLock(wsfsprotocol.FILELOCK_WRITELOCK, 100, 10), false)
	if !IsConflict(err) {
		t.Fatalf("write lock on [100,110) = %v, want a conflict; the unlock released the wrong range", err)
	}
	if err := SetLock(int(second.Fd()), testLock(wsfsprotocol.FILELOCK_WRITELOCK, 0, 10), false); err != nil {
		t.Fatalf("write lock on the unlocked range = %v, want success", err)
	}
}

func TestGetLockReportsConflictingRange(t *testing.T) {
	first, second := openTempFile(t)

	if err := SetLock(int(first.Fd()), testLock(wsfsprotocol.FILELOCK_WRITELOCK, 200, 30), false); err != nil {
		t.Fatal(err)
	}
	got, err := GetLock(int(second.Fd()), testLock(wsfsprotocol.FILELOCK_WRITELOCK, 210, 10))
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != wsfsprotocol.FILELOCK_WRITELOCK || got.Start != 200 || got.Size != 30 {
		t.Fatalf("conflicting lock = %+v, want write lock [200,230)", got)
	}
}
