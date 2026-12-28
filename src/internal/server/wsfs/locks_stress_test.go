//go:build linux

package wsfs

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"
)

// TestLockHandleConcurrentLifecycle drives the same acquire/set/unlock-all
// sequence that the lock commands use, from several goroutines per owner. It
// must never hand a closed descriptor to the kernel.
func TestLockHandleConcurrentLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fd := int(f.Fd())

	s := &session{}
	defer s.clearLockHandles()

	shared := lockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 1)
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		owner := uint64(g/2 + 1) // two goroutines share one owner and descriptor
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				key, h, err := s.acquireLockHandle(fd, owner)
				if err != nil {
					errCh <- err
					return
				}
				err = h.setLock(shared)
				if err != nil && !ofdlock.IsConflict(err) {
					errCh <- err
					s.releaseLockHandle(key, h)
					return
				}
				if err := h.setLock(lockInfo(wsfsprotocol.FILELOCK_UNLOCK, 0, 0)); err != nil {
					s.releaseLockHandle(key, h)
					errCh <- err
					return
				}
				s.releaseLockHandle(key, h)

				if k, hh, ok := s.borrowLockHandle(fd, owner); ok {
					if _, err := ofdlock.GetLock(hh.fd, shared); err != nil {
						errCh <- err
					}
					s.releaseLockHandle(k, hh)
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("lock lifecycle: %v", err)
	}
}
