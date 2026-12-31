//go:build linux

package wsfs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
)

func flockInfo(typ uint8) wsfsprotocol.FileLockInfo {
	return wsfsprotocol.FileLockInfo{
		Type:   typ,
		Domain: wsfsprotocol.LOCK_DOMAIN_FLOCK,
	}
}

func ofdLockInfo(typ uint8, owner, start, size uint64) wsfsprotocol.FileLockInfo {
	return wsfsprotocol.FileLockInfo{
		Type:   typ,
		Start:  start,
		Size:   size,
		Owner:  owner,
		Domain: wsfsprotocol.LOCK_DOMAIN_POSIX_OFD,
	}
}

func createLockTestFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lockfile")
	if err := os.WriteFile(path, []byte("wsfs-lock-test"), 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}
	return path
}

func openSessionFD(t *testing.T, s *session, path string) (uint32, int) {
	t.Helper()
	rawFD, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	return s.newFD(sfd_t(rawFD), false), rawFD
}

func assertFlockConflict(t *testing.T, path string, wantConflict bool) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open probe file: %v", err)
	}
	defer f.Close()
	err = setFlock(int(f.Fd()), wsfsprotocol.FILELOCK_WRITELOCK, false)
	if wantConflict {
		if !ofdlock.IsConflict(err) {
			if err == nil {
				_ = setFlock(int(f.Fd()), wsfsprotocol.FILELOCK_UNLOCK, false)
			}
			t.Fatalf("probe flock err = %v, want conflict", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("probe flock err = %v, want nil", err)
	}
	if err := setFlock(int(f.Fd()), wsfsprotocol.FILELOCK_UNLOCK, false); err != nil {
		t.Fatalf("probe flock unlock: %v", err)
	}
}

func assertOFDLockConflict(t *testing.T, path string, wantConflict bool) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open probe file: %v", err)
	}
	defer f.Close()
	err = ofdlock.SetLock(int(f.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 0, 0), false)
	if wantConflict {
		if !ofdlock.IsConflict(err) {
			if err == nil {
				_ = ofdlock.SetLock(int(f.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_UNLOCK, 0, 0, 0), false)
			}
			t.Fatalf("probe OFD lock err = %v, want conflict", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("probe OFD lock err = %v, want nil", err)
	}
	if err := ofdlock.SetLock(int(f.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_UNLOCK, 0, 0, 0), false); err != nil {
		t.Fatalf("probe OFD unlock: %v", err)
	}
}

func waitDone(t *testing.T, ch <-chan struct{}, timeout time.Duration, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func resumeLockSession(t *testing.T, s *session) *websocket.Conn {
	t.Helper()
	// Release the pre-lock so the WebSocket resume handshake can attach.
	s.Lock.Unlock()

	h := NewHandler(nil, util.FsIds{}, FeatureOptions{}, s.registry)
	user := &storage.User{Name: s.Username, Storage: s.storage, MaxSessions: 1}
	served := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h.ServeHTTP(w, req, user)
		close(served)
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:   http.Header{"X-Wsfs-Resume": []string{s.Id}},
		Subprotocols: []string{wsfsprotocol.WSSubprotocol},
	})
	if err != nil {
		t.Fatalf("dial resume: %v", err)
	}
	waitDone(t, served, 2*time.Second, "server takeConn")

	return conn
}

func hibernateLockSession(t *testing.T, s *session, conn *websocket.Conn) {
	t.Helper()
	// Ungraceful disconnect triggers hibernation rather than destruction.
	_ = conn.CloseNow()
	// Reclaim the session lock for destroySession.
	waitUntil(t, 2*time.Second, s.Lock.TryLock, "session hibernation")
}

func TestLockResultDuringResume(t *testing.T) {
	s := lockTestSession(t)
	path := createLockTestFile(t)
	_, holder := openSessionFD(t, s, path)
	fd, _ := openSessionFD(t, s, path)
	// Use a separate description so only the waiter sends a notification.
	if err := setFlock(holder, wsfsprotocol.FILELOCK_WRITELOCK, false); err != nil {
		t.Fatal(err)
	}
	s.cmdSetFileLockCommon(1, fd, flockInfo(wsfsprotocol.FILELOCK_WRITELOCK), true)
	if s.lockWaits.count.Load() != 1 {
		t.Fatal("expected a pending waiter")
	}
	// Let the retry worker notify concurrently with takeConn. Whether it
	// sees the new connection or not, the final result must be available.
	if err := setFlock(holder, wsfsprotocol.FILELOCK_UNLOCK, false); err != nil {
		t.Fatal(err)
	}
	conn := resumeLockSession(t, s)
	defer hibernateLockSession(t, s, conn)
	waitUntil(t, 2*time.Second, func() bool { return s.reliable.count() == 1 }, "lock result during resume")
	checkLockResults(t, s, [2]uint8{1, wsfsprotocol.ErrorOK})
}

func TestHibernatePreservesLocks(t *testing.T) {
	s := lockTestSession(t)
	path := createLockTestFile(t)
	fd, _ := openSessionFD(t, s, path)
	s.cmdSetFileLock(1, wsfsprotocol.CmdSetFileLockStruct{
		FD:       fd,
		FileLock: ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0),
	})
	s.cmdSetFileLock(2, wsfsprotocol.CmdSetFileLockStruct{
		FD:       fd,
		FileLock: flockInfo(wsfsprotocol.FILELOCK_WRITELOCK),
	})
	assertOFDLockConflict(t, path, true)
	assertFlockConflict(t, path, true)
	waitingFD, _ := openSessionFD(t, s, path)
	s.cmdSetFileLockCommon(3, waitingFD, flockInfo(wsfsprotocol.FILELOCK_WRITELOCK), true)
	conn := resumeLockSession(t, s)
	hibernateLockSession(t, s, conn)

	assertOFDLockConflict(t, path, true)
	assertFlockConflict(t, path, true)
	if s.lockWaits.count.Load() != 1 {
		t.Fatal("lost hibernating waiter")
	}
	s.cmdSetFileLockCommon(4, fd, flockInfo(wsfsprotocol.FILELOCK_UNLOCK), false)
	waitUntil(t, time.Second*2, func() bool { return s.reliable.count() == 4 }, "lock acquired in hibernation")
	assertFlockConflict(t, path, true)

	// Clean up by destroying the hibernated session.
	s.registry.destroySession(s)
	assertOFDLockConflict(t, path, false)
	assertFlockConflict(t, path, false)
}

func lockTestSession(t *testing.T) *session {
	t.Helper()
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
	t.Cleanup(r.Stop)
	_, s, err := r.newSession("alice", 1, testStorage(t), util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.destroySession(s) })
	return s
}

func checkLockResults(t *testing.T, s *session, want ...[2]uint8) {
	t.Helper()
	got := decodeBodies(t, s.reliable.read(1<<20))
	if len(got) != len(want) {
		t.Fatalf("results %v, want %v", got, want)
	}
	for i, w := range want {
		if len(got[i]) < 2 || got[i][0] != w[0] || got[i][1] != w[1] {
			t.Fatalf("result %d = %v, want %v", i, got[i], w)
		}
	}
}

func TestDestroySessionCancelsLockWaits(t *testing.T) {
	for _, domain := range []string{"OFD", "flock"} {
		for _, holder := range []string{"same", "external"} {
			t.Run(domain+"/"+holder, func(t *testing.T) {
				s := lockTestSession(t)
				r := s.registry
				path := createLockTestFile(t)
				h := s
				if holder == "external" {
					h = lockTestSession(t)
				}
				holderFD, _ := openSessionFD(t, h, path)
				info := func(i uint64) wsfsprotocol.FileLockInfo {
					if domain == "flock" {
						return flockInfo(wsfsprotocol.FILELOCK_WRITELOCK)
					}
					return ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, i, 0, 0)
				}
				h.cmdSetFileLockCommon(1, holderFD, info(1), false)
				var wg sync.WaitGroup
				for i := range 8 {
					fd, _ := openSessionFD(t, s, path)
					wg.Go(func() {
						s.cmdSetFileLockWait(uint8(i+2), wsfsprotocol.CmdSetFileLockWaitStruct{FD: fd, FileLock: info(uint64(i + 2))})
					})
				}
				wg.Wait()
				if n := s.lockWaits.count.Load(); n != 8 {
					t.Fatalf("pending = %d", n)
				}
				done := make(chan struct{})
				go func() { r.destroySession(s); close(done) }()
				waitDone(t, done, time.Second, "session destruction")
				waitForSessionRemoval(t, r, s.Id)
				if domain == "flock" {
					assertFlockConflict(t, path, h != s)
				} else {
					assertOFDLockConflict(t, path, h != s)
				}
				_, next, err := r.newSession("alice", 1, s.storage, util.FsIds{}, FeatureOptions{})
				if err != nil {
					t.Fatal(err)
				}
				r.destroySession(next)
			})
		}
	}
}

func TestLockWaitQueueLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		holder, _ := openSessionFD(t, s, path)
		fd, _ := openSessionFD(t, s, path)
		lock := flockInfo(wsfsprotocol.FILELOCK_WRITELOCK)
		s.cmdSetFileLockCommon(1, holder, lock, false)
		s.cmdSetFileLockCommon(2, fd, lock, false)
		if s.lockWaits.incoming != nil {
			t.Fatal("nonblocking conflict started worker")
		}
		for i := range defaultLockWaitLimit {
			s.cmdSetFileLockCommon(uint8(i+10), fd, lock, true)
		}
		synctest.Wait()
		s.cmdSetFileLockCommon(3, fd, lock, true)
		// A full queue does not prevent a successful first attempt or an unlock.
		s.cmdSetFileLockCommon(4, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0), true)
		s.cmdSetFileLockCommon(5, holder, flockInfo(wsfsprotocol.FILELOCK_UNLOCK), false)
		want := [][2]uint8{{1, 0}, {2, wsfsprotocol.ErrorLockConflict}, {3, wsfsprotocol.ErrorBusy}, {4, 0}, {5, 0}}
		checkLockResults(t, s, want...)
		time.Sleep(time.Millisecond)
		synctest.Wait()
		for i := range defaultLockWaitLimit {
			want = append(want, [2]uint8{uint8(i + 10), 0})
		}
		checkLockResults(t, s, want...)
		if s.lockWaits.count.Load() != 0 {
			t.Fatal("queue did not drain")
		}
	})
}

func TestLargeLockWaitLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		s.lockWaitOpts.limit = 4097
		for range 4097 {
			if !s.queueLockWait(lockWaiter{}) {
				t.Fatal("unexpected lock wait rejection")
			}
		}
		synctest.Wait()
		if n := s.lockWaits.count.Load(); n != 4097 {
			t.Fatalf("pending = %d, want 4097", n)
		}
	})
}

func TestLockWaitGenerations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		fd, _ := openSessionFD(t, s, path)
		set := func(mark uint8, owner uint64, start uint64, typ uint8) {
			s.cmdSetFileLockCommon(mark, fd, ofdLockInfo(typ, owner, start, 1), true)
			synctest.Wait()
		}
		advance := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
		const write = wsfsprotocol.FILELOCK_WRITELOCK
		const unlock = wsfsprotocol.FILELOCK_UNLOCK
		set(1, 1, 0, write)
		set(2, 2, 0, write)
		// 1+2+4+8+16+32+15*64 = 1023 ms to enter the slow generation.
		advance(1023 * time.Millisecond)
		set(3, 1, 0, unlock)
		set(4, 1, 1, write)
		set(5, 3, 1, write)
		set(6, 1, 1, unlock)
		want := [][2]uint8{{1, 0}, {3, 0}, {4, 0}, {6, 0}}
		checkLockResults(t, s, want...)
		advance(time.Millisecond)
		want = append(want, [2]uint8{5, 0})
		checkLockResults(t, s, want...)
		advance(998 * time.Millisecond)
		checkLockResults(t, s, want...)
		advance(time.Millisecond)
		want = append(want, [2]uint8{2, 0})
		checkLockResults(t, s, want...)
		// After idle the next waiter starts at 1 ms again.
		advance(time.Hour)
		set(7, 4, 0, write)
		set(8, 2, 0, unlock)
		advance(time.Millisecond)
		checkLockResults(t, s, append(want, [2]uint8{8, 0}, [2]uint8{7, 0})...)
	})
}

func TestLockWaitKeepsOFDHandleAcrossUnlock(t *testing.T) {
	s := lockTestSession(t)
	path := createLockTestFile(t)
	fd, raw := openSessionFD(t, s, path)
	set := func(mark uint8, owner uint64, typ uint8) {
		s.cmdSetFileLockCommon(mark, fd, ofdLockInfo(typ, owner, 0, 0), true)
	}
	// Owner 2 already holds a disjoint range on the same handle.
	s.cmdSetFileLockCommon(9, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 1, 1), false)
	s.cmdSetFileLockCommon(1, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 1), false)
	set(2, 2, wsfsprotocol.FILELOCK_WRITELOCK)
	key, h, ok := s.borrowLockHandle(raw, 2)
	if !ok {
		t.Fatal("missing owner handle")
	}
	s.releaseLockHandle(key, h)
	set(3, 2, wsfsprotocol.FILELOCK_UNLOCK)
	if current, _ := s.lockHandles.Load(key); current != h {
		t.Fatal("whole-file unlock retired a waiting owner's handle")
	}
	set(4, 1, wsfsprotocol.FILELOCK_UNLOCK)
	waitUntil(t, 2*time.Second, func() bool { return s.reliable.count() == 5 }, "OFD retry")
	assertOFDLockConflict(t, path, true)
	set(5, 2, wsfsprotocol.FILELOCK_UNLOCK)
	assertOFDLockConflict(t, path, false)
}

func TestOFDWaitAfterChmod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		fd, raw := openSessionFD(t, s, path)
		s.cmdSetFileLockCommon(1, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0), false)
		s.cmdSetFileLockCommon(2, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 0, 0), true)
		synctest.Wait()
		key, h, ok := s.borrowLockHandle(raw, 2)
		if !ok {
			t.Fatal("waiter did not retain its first handle")
		}
		s.releaseLockHandle(key, h)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, [2]uint8{1, 0})
		s.cmdSetFileLockCommon(3, fd, ofdLockInfo(wsfsprotocol.FILELOCK_UNLOCK, 1, 0, 0), false)
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{3, 0}, [2]uint8{2, 0})
		if current, _ := s.lockHandles.Load(key); current != h {
			t.Fatal("retry replaced the original handle")
		}
		s.cmdSetFileLockCommon(4, fd, ofdLockInfo(wsfsprotocol.FILELOCK_UNLOCK, 2, 0, 0), false)
		if _, ok := s.lockHandles.Load(key); ok {
			t.Fatal("handle retained after successful wait and unlock")
		}
	})
}

func TestCloseSharedOFDWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		holder, raw := openSessionFD(t, s, path)
		first, _ := openSessionFD(t, s, path)
		second, _ := openSessionFD(t, s, path)
		s.cmdSetFileLockCommon(1, holder, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0), false)
		lock := ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 0, 0)
		s.cmdSetFileLockCommon(2, first, lock, true)
		s.cmdSetFileLockCommon(3, second, lock, true)
		synctest.Wait()
		key, h, ok := s.borrowLockHandle(raw, 2)
		if !ok {
			t.Fatal("missing shared handle")
		}
		s.releaseLockHandle(key, h)
		s.cmdClose(4, wsfsprotocol.CmdCloseStruct{FD: first})
		time.Sleep(time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{2, wsfsprotocol.ErrorInvalidFD})
		if current, _ := s.lockHandles.Load(key); current != h {
			t.Fatal("first close retired the second waiter's handle")
		}
		s.cmdClose(5, wsfsprotocol.CmdCloseStruct{FD: second})
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{2, wsfsprotocol.ErrorInvalidFD}, [2]uint8{3, wsfsprotocol.ErrorInvalidFD})
		if _, ok := s.lockHandles.Load(key); ok {
			t.Fatal("last canceled wait retained an unlocked handle")
		}
	})
}

func TestDestroyClosesReferencedOFDHandle(t *testing.T) {
	s := lockTestSession(t)
	path := createLockTestFile(t)
	fd, _ := openSessionFD(t, s, path)
	// Owner 2 holds byte 1 while waiting for byte 0 on the same description.
	s.cmdSetFileLockCommon(1, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 1), false)
	s.cmdSetFileLockCommon(2, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 1, 1), false)
	s.cmdSetFileLockCommon(3, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 0, 1), true)
	checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{2, 0})
	s.registry.destroySession(s)
	assertOFDLockConflict(t, path, false)
}

func TestCloseDuringLockWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		other := createLockTestFile(t)
		holder, _ := openSessionFD(t, s, path)
		fd, raw := openSessionFD(t, s, path)
		lock := flockInfo(wsfsprotocol.FILELOCK_WRITELOCK)
		s.cmdSetFileLockCommon(1, holder, lock, false)
		s.cmdSetFileLockCommon(2, fd, lock, true)
		synctest.Wait()
		s.cmdClose(3, wsfsprotocol.CmdCloseStruct{FD: fd})
		_, newRaw := openSessionFD(t, s, other)
		if raw != newRaw {
			t.Log("OS did not reuse descriptor")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{2, wsfsprotocol.ErrorInvalidFD})
		assertFlockConflict(t, other, false)
	})
}

// A stream of new fast waiters must neither retry slow locks early nor push
// the next slow scan back indefinitely.
func TestSlowLockWaitWithContinuousArrivals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		fd, _ := openSessionFD(t, s, path)
		set := func(mark uint8, owner uint64, start uint64, typ uint8) {
			s.cmdSetFileLockCommon(mark, fd, ofdLockInfo(typ, owner, start, 1), true)
			synctest.Wait()
		}
		set(1, 1, 0, wsfsprotocol.FILELOCK_WRITELOCK)
		set(2, 2, 0, wsfsprotocol.FILELOCK_WRITELOCK)
		time.Sleep(1023 * time.Millisecond)
		synctest.Wait()
		set(3, 1, 0, wsfsprotocol.FILELOCK_UNLOCK)
		set(4, 1, 1, wsfsprotocol.FILELOCK_WRITELOCK)
		for i := range 20 {
			set(uint8(10+i), 3, 1, wsfsprotocol.FILELOCK_WRITELOCK)
			time.Sleep(50 * time.Millisecond)
			synctest.Wait()
			if i < 19 && s.reliable.count() != 3 {
				t.Fatal("slow waiter ran early")
			}
		}
		time.Sleep(lockRetryMax)
		synctest.Wait()
		checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{3, 0}, [2]uint8{4, 0}, [2]uint8{2, 0})
	})
}

func TestConcurrentLockWaitAdmission(t *testing.T) {
	s := lockTestSession(t)
	path := createLockTestFile(t)
	fd, raw := openSessionFD(t, s, path)
	req := func(owner uint64) wsfsprotocol.FileLockInfo {
		return ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, owner, 0, 0)
	}
	s.cmdSetFileLockCommon(1, fd, req(1), false)
	var wg sync.WaitGroup
	for i := range 2 * defaultLockWaitLimit {
		wg.Go(func() {
			s.cmdSetFileLockCommon(uint8(i+2), fd, req(uint64(i+2)), true)
		})
	}
	wg.Wait()
	if n := s.lockWaits.count.Load(); n != defaultLockWaitLimit {
		t.Fatalf("pending = %d", n)
	}
	results := decodeBodies(t, s.reliable.read(1<<20))
	if len(results) != 1+defaultLockWaitLimit {
		t.Fatalf("unexpected result count %d", len(results))
	}
	for _, body := range results[1:] {
		if body[1] != wsfsprotocol.ErrorBusy {
			t.Fatalf("unexpected response %v", body)
		}
		if _, _, ok := s.borrowLockHandle(raw, uint64(body[0])); ok {
			t.Fatalf("rejected owner %d still has an open handle", body[0])
		}
	}
}

func TestLockWaitConfigSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewSessionRegistry(config.WSFS{LockWaitLimit: 1, LockSlowThresholdMs: 3, LockSlowIntervalMs: 100})
		t.Cleanup(r.Stop)
		create := func() *session {
			_, s, err := r.newSession("alice", 0, testStorage(t), util.FsIds{}, FeatureOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { r.destroySession(s) })
			return s
		}
		s := create()
		// Reload before the first conflict lazily starts the worker.
		r.Reconfigure(config.WSFS{})
		if got := create().lockWaitOpts; got != (lockWaitOptions{limit: 64, slowThreshold: time.Second, slowInterval: time.Second}) {
			t.Fatalf("new session did not receive defaults: %+v", got)
		}
		path := createLockTestFile(t)
		holder, _ := openSessionFD(t, s, path)
		fd, _ := openSessionFD(t, s, path)
		lock := flockInfo(wsfsprotocol.FILELOCK_WRITELOCK)
		s.cmdSetFileLockCommon(1, holder, lock, false)
		s.cmdSetFileLockCommon(2, fd, lock, true)
		s.cmdSetFileLockCommon(3, fd, lock, true)
		synctest.Wait()
		time.Sleep(3 * time.Millisecond)
		synctest.Wait()
		s.cmdSetFileLockCommon(4, holder, flockInfo(wsfsprotocol.FILELOCK_UNLOCK), false)
		want := [][2]uint8{{1, 0}, {3, wsfsprotocol.ErrorBusy}, {4, 0}}
		time.Sleep(99 * time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, want...)
		time.Sleep(time.Millisecond)
		synctest.Wait()
		checkLockResults(t, s, append(want, [2]uint8{2, 0})...)
	})
}

func TestLockWaitStartsAtReliableLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := lockTestSession(t)
		path := createLockTestFile(t)
		holder, _ := openSessionFD(t, s, path)
		fd, _ := openSessionFD(t, s, path)
		lock := flockInfo(wsfsprotocol.FILELOCK_WRITELOCK)
		s.cmdSetFileLockCommon(1, holder, lock, false)
		release := make(chan struct{})
		defer close(release)
		for range 63 {
			if !s.reliableGroup.TryGo(func() error { <-release; return nil }) {
				t.Fatal("expected 64 reliable slots")
			}
		}
		start := make(chan struct{})
		if !s.reliableGroup.TryGo(func() error {
			<-start
			s.cmdSetFileLockCommon(2, fd, lock, true)
			return nil
		}) {
			t.Fatal("last reliable slot unavailable")
		}
		if s.reliableGroup.TryGo(func() error { return nil }) {
			t.Error("accepted a 65th concurrent reliable task")
		}
		close(start)
		synctest.Wait()
		if s.lockWaits.count.Load() != 1 || !s.reliableGroup.TryGo(func() error { return nil }) {
			t.Fatal("retry worker blocked or occupied the last reliable slot")
		}
	})
}

func TestLockRetryRejectsReusedFD(t *testing.T) {
	for _, lock := range []wsfsprotocol.FileLockInfo{
		flockInfo(wsfsprotocol.FILELOCK_WRITELOCK),
		ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 0, 0),
	} {
		synctest.Test(t, func(t *testing.T) {
			s := lockTestSession(t)
			path := createLockTestFile(t)
			holder, _ := openSessionFD(t, s, path)
			fd, raw := openSessionFD(t, s, path)
			held := lock
			held.Owner = 1
			s.cmdSetFileLockCommon(1, holder, held, false)
			s.cmdSetFileLockCommon(2, fd, lock, true)
			synctest.Wait()
			// Simulate wraparound and OS descriptor reuse without relying on
			// the kernel's choice of descriptor for the next open.
			s.fds.Delete(fd)
			s.fdLast.Store(fd - 1)
			if s.newFD(sfd_t(raw), false) != fd {
				t.Fatal("failed to reuse FD")
			}
			time.Sleep(lockRetryMin)
			synctest.Wait()
			checkLockResults(t, s, [2]uint8{1, 0}, [2]uint8{2, wsfsprotocol.ErrorInvalidFD})
		})
	}
}
