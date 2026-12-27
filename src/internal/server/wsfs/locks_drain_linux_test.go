//go:build linux

package wsfs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

func flockInfo(typ uint8) wsfsprotocol.FileLockInfo {
	return wsfsprotocol.FileLockInfo{
		Type:   typ,
		Whence: wsfsprotocol.WHENCE_SET,
		Domain: wsfsprotocol.LOCK_DOMAIN_FLOCK,
	}
}

func ofdLockInfo(typ uint8, owner, start, size uint64) wsfsprotocol.FileLockInfo {
	return wsfsprotocol.FileLockInfo{
		Type:   typ,
		Whence: wsfsprotocol.WHENCE_SET,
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
	return s.newFD(sfd_t(rawFD)), rawFD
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

func startLockWaiter(s *session, clientMark uint8, fd uint32, info wsfsprotocol.FileLockInfo) (started <-chan struct{}, done <-chan struct{}) {
	startedCh := make(chan struct{})
	doneCh := make(chan struct{})
	s.reliableGroup.Go(func() error {
		close(startedCh)
		defer close(doneCh)
		s.cmdSetFileLockWait(clientMark, wsfsprotocol.CmdSetFileLockWaitStruct{
			FD:       fd,
			FileLock: info,
		})
		return nil
	})
	return startedCh, doneCh
}

func waitDone(t *testing.T, ch <-chan struct{}, timeout time.Duration, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func ensureStillBlocked(t *testing.T, ch <-chan struct{}, d time.Duration, desc string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s completed unexpectedly", desc)
	case <-time.After(d):
	}
}

func TestDestroySessionSameSessionOFDConflict(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
	t.Cleanup(r.Stop)

	id, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := createLockTestFile(t)
	fd, _ := openSessionFD(t, s, path)

	s.cmdSetFileLock(1, wsfsprotocol.CmdSetFileLockStruct{
		FD:       fd,
		FileLock: ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0),
	})
	assertOFDLockConflict(t, path, true)

	started, waiterDone := startLockWaiter(s, 2, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 0, 0))
	waitDone(t, started, time.Second, "OFD waiter start")
	ensureStillBlocked(t, waiterDone, 50*time.Millisecond, "OFD waiter")

	destroyDone := make(chan struct{})
	go func() {
		r.destroySession(s)
		close(destroyDone)
	}()

	waitDone(t, destroyDone, 2*time.Second, "session destruction")
	waitDone(t, waiterDone, time.Second, "OFD waiter exit")
	waitForSessionRemoval(t, r, id)
	assertOFDLockConflict(t, path, false)

	_, s2, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("quota not released after destruction: %v", err)
	}
	r.destroySession(s2)
}

func TestDestroySessionSameSessionFlockConflict(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
	t.Cleanup(r.Stop)

	id, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path := createLockTestFile(t)
	fd1, _ := openSessionFD(t, s, path)
	fd2, _ := openSessionFD(t, s, path)

	s.cmdSetFileLock(1, wsfsprotocol.CmdSetFileLockStruct{
		FD:       fd1,
		FileLock: flockInfo(wsfsprotocol.FILELOCK_WRITELOCK),
	})
	assertFlockConflict(t, path, true)

	started, waiterDone := startLockWaiter(s, 2, fd2, flockInfo(wsfsprotocol.FILELOCK_WRITELOCK))
	waitDone(t, started, time.Second, "flock waiter start")
	ensureStillBlocked(t, waiterDone, 50*time.Millisecond, "flock waiter")

	destroyDone := make(chan struct{})
	go func() {
		r.destroySession(s)
		close(destroyDone)
	}()

	waitDone(t, destroyDone, 2*time.Second, "session destruction")
	waitDone(t, waiterDone, time.Second, "flock waiter exit")
	waitForSessionRemoval(t, r, id)
	assertFlockConflict(t, path, false)

	_, s2, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("quota not released after destruction: %v", err)
	}
	r.destroySession(s2)
}

func TestDestroySessionOneHolderEightWaiters(t *testing.T) {
	const waiters = 8

	t.Run("OFD", func(t *testing.T) {
		st := testStorage(t)
		r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
		t.Cleanup(r.Stop)

		_, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := createLockTestFile(t)
		fd, _ := openSessionFD(t, s, path)

		s.cmdSetFileLock(1, wsfsprotocol.CmdSetFileLockStruct{
			FD:       fd,
			FileLock: ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0),
		})

		doneChs := make([]<-chan struct{}, waiters)
		for i := range waiters {
			started, done := startLockWaiter(s, uint8(i+2), fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, uint64(i+2), 0, 0))
			waitDone(t, started, time.Second, "OFD waiter start")
			doneChs[i] = done
		}
		ensureStillBlocked(t, doneChs[0], 50*time.Millisecond, "OFD waiter 0")

		destroyDone := make(chan struct{})
		go func() {
			r.destroySession(s)
			close(destroyDone)
		}()

		waitDone(t, destroyDone, 3*time.Second, "OFD 1+8 session destruction")
		for i, ch := range doneChs {
			waitDone(t, ch, time.Second, "OFD waiter exit")
			_ = i
		}
		assertOFDLockConflict(t, path, false)
	})

	t.Run("FLOCK", func(t *testing.T) {
		st := testStorage(t)
		r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
		t.Cleanup(r.Stop)

		_, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := createLockTestFile(t)
		holderFD, _ := openSessionFD(t, s, path)

		s.cmdSetFileLock(1, wsfsprotocol.CmdSetFileLockStruct{
			FD:       holderFD,
			FileLock: flockInfo(wsfsprotocol.FILELOCK_WRITELOCK),
		})

		doneChs := make([]<-chan struct{}, waiters)
		for i := range waiters {
			waiterFD, _ := openSessionFD(t, s, path)
			started, done := startLockWaiter(s, uint8(i+2), waiterFD, flockInfo(wsfsprotocol.FILELOCK_WRITELOCK))
			waitDone(t, started, time.Second, "flock waiter start")
			doneChs[i] = done
		}
		ensureStillBlocked(t, doneChs[0], 50*time.Millisecond, "flock waiter 0")

		destroyDone := make(chan struct{})
		go func() {
			r.destroySession(s)
			close(destroyDone)
		}()

		waitDone(t, destroyDone, 3*time.Second, "flock 1+8 session destruction")
		for _, ch := range doneChs {
			waitDone(t, ch, time.Second, "flock waiter exit")
		}
		assertFlockConflict(t, path, false)
	})
}

func TestDestroySessionLockAcquiredDuringDrainReleasedImmediately(t *testing.T) {
	t.Run("OFD", func(t *testing.T) {
		st := testStorage(t)
		r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
		t.Cleanup(r.Stop)

		_, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := createLockTestFile(t)
		fd, _ := openSessionFD(t, s, path)

		// External holder blocks the session's waiter until after draining begins.
		ext, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer ext.Close()
		if err := ofdlock.SetLock(int(ext.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 0, 0), false); err != nil {
			t.Fatal(err)
		}

		started, waiterDone := startLockWaiter(s, 1, fd, ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0))
		waitDone(t, started, time.Second, "OFD waiter start")
		ensureStillBlocked(t, waiterDone, 50*time.Millisecond, "OFD waiter")

		// Hold reliableGroup open after waiter finishes so we can inspect lock
		// state before clearFDs() closes the handles.
		keepAlive := make(chan struct{})
		s.reliableGroup.Go(func() error {
			<-keepAlive
			return nil
		})

		destroyDone := make(chan struct{})
		go func() {
			r.destroySession(s)
			close(destroyDone)
		}()

		waitUntil(t, 2*time.Second, func() bool {
			return s.drainingLocks.Load()
		}, "drainingLocks set")

		// Release external lock; waiter acquires the lock during drain and must
		// immediately release it before clearFDs() runs.
		if err := ofdlock.SetLock(int(ext.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_UNLOCK, 0, 0, 0), false); err != nil {
			t.Fatal(err)
		}
		waitDone(t, waiterDone, 2*time.Second, "OFD waiter exit after external unlock")

		// Even before clearFDs() runs, the newly acquired lock must already be released.
		assertOFDLockConflict(t, path, false)

		// A new lock request arriving while draining must not acquire a lock either.
		s.cmdSetFileLock(2, wsfsprotocol.CmdSetFileLockStruct{
			FD:       fd,
			FileLock: ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 2, 0, 0),
		})
		assertOFDLockConflict(t, path, false)

		close(keepAlive)
		waitDone(t, destroyDone, 2*time.Second, "session destruction")
	})

	t.Run("FLOCK", func(t *testing.T) {
		st := testStorage(t)
		r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
		t.Cleanup(r.Stop)

		_, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := createLockTestFile(t)
		fd, _ := openSessionFD(t, s, path)

		ext, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer ext.Close()
		if err := setFlock(int(ext.Fd()), wsfsprotocol.FILELOCK_WRITELOCK, false); err != nil {
			t.Fatal(err)
		}

		started, waiterDone := startLockWaiter(s, 1, fd, flockInfo(wsfsprotocol.FILELOCK_WRITELOCK))
		waitDone(t, started, time.Second, "flock waiter start")
		ensureStillBlocked(t, waiterDone, 50*time.Millisecond, "flock waiter")

		keepAlive := make(chan struct{})
		s.reliableGroup.Go(func() error {
			<-keepAlive
			return nil
		})

		destroyDone := make(chan struct{})
		go func() {
			r.destroySession(s)
			close(destroyDone)
		}()

		waitUntil(t, 2*time.Second, func() bool {
			return s.drainingLocks.Load()
		}, "drainingLocks set")

		if err := setFlock(int(ext.Fd()), wsfsprotocol.FILELOCK_UNLOCK, false); err != nil {
			t.Fatal(err)
		}
		waitDone(t, waiterDone, 2*time.Second, "flock waiter exit after external unlock")

		// Even before clearFDs() runs, the newly acquired lock must already be released.
		assertFlockConflict(t, path, false)

		// A new lock request arriving while draining must not acquire a lock either.
		s.cmdSetFileLock(2, wsfsprotocol.CmdSetFileLockStruct{
			FD:       fd,
			FileLock: flockInfo(wsfsprotocol.FILELOCK_WRITELOCK),
		})
		assertFlockConflict(t, path, false)

		close(keepAlive)
		waitDone(t, destroyDone, 2*time.Second, "session destruction")
	})
}

func TestDestroySessionExternalHolderKeepsQuotaUntilReleased(t *testing.T) {
	runCase := func(t *testing.T, domain uint8) {
		st := testStorage(t)
		r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 2})
		t.Cleanup(r.Stop)

		id, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := createLockTestFile(t)
		fd, _ := openSessionFD(t, s, path)

		ext, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer ext.Close()

		var lockReq wsfsprotocol.FileLockInfo
		if domain == wsfsprotocol.LOCK_DOMAIN_POSIX_OFD {
			if err := ofdlock.SetLock(int(ext.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 0, 0, 0), false); err != nil {
				t.Fatal(err)
			}
			lockReq = ofdLockInfo(wsfsprotocol.FILELOCK_WRITELOCK, 1, 0, 0)
		} else {
			if err := setFlock(int(ext.Fd()), wsfsprotocol.FILELOCK_WRITELOCK, false); err != nil {
				t.Fatal(err)
			}
			lockReq = flockInfo(wsfsprotocol.FILELOCK_WRITELOCK)
		}

		started, waiterDone := startLockWaiter(s, 1, fd, lockReq)
		waitDone(t, started, time.Second, "waiter start")
		ensureStillBlocked(t, waiterDone, 50*time.Millisecond, "waiter")

		destroyDone := make(chan struct{})
		go func() {
			r.destroySession(s)
			close(destroyDone)
		}()

		waitUntil(t, 2*time.Second, func() bool {
			return s.drainingLocks.Load() && r.getSession(id) == nil
		}, "session entering destruction")

		// While external holder keeps the lock, destruction stays pending and
		// quota remains occupied.
		ensureStillBlocked(t, destroyDone, 100*time.Millisecond, "session destruction while external lock held")
		if s.Lock.TryLock() {
			s.Lock.Unlock()
			t.Fatal("destroying session lock was unexpectedly unlocked")
		}
		if _, _, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrUserSessionLimitReached) {
			t.Fatalf("alice quota err = %v, want ErrUserSessionLimitReached", err)
		}

		// Bob can use the remaining global slot, then charlie hits the global limit
		// because alice's destroying session still occupies 1 global slot.
		_, sBob, err := r.newSession("bob", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatalf("bob session: %v", err)
		}
		defer r.destroySession(sBob)
		if _, _, err := r.newSession("charlie", 1, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
			t.Fatalf("charlie quota err = %v, want ErrGlobalSessionLimitReached", err)
		}

		// Once external holder releases the lock, destruction completes and
		// alice's quota is freed.
		if domain == wsfsprotocol.LOCK_DOMAIN_POSIX_OFD {
			if err := ofdlock.SetLock(int(ext.Fd()), ofdLockInfo(wsfsprotocol.FILELOCK_UNLOCK, 0, 0, 0), false); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := setFlock(int(ext.Fd()), wsfsprotocol.FILELOCK_UNLOCK, false); err != nil {
				t.Fatal(err)
			}
		}

		waitDone(t, destroyDone, 2*time.Second, "session destruction after external unlock")
		waitDone(t, waiterDone, time.Second, "waiter exit")
		waitForSessionRemoval(t, r, id)

		if domain == wsfsprotocol.LOCK_DOMAIN_POSIX_OFD {
			assertOFDLockConflict(t, path, false)
		} else {
			assertFlockConflict(t, path, false)
		}

		_, sAlice2, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatalf("alice new session after destruction: %v", err)
		}
		r.destroySession(sAlice2)
	}

	t.Run("OFD", func(t *testing.T) {
		runCase(t, wsfsprotocol.LOCK_DOMAIN_POSIX_OFD)
	})
	t.Run("FLOCK", func(t *testing.T) {
		runCase(t, wsfsprotocol.LOCK_DOMAIN_FLOCK)
	})
}

func TestHibernatePreservesLocks(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 2})
	t.Cleanup(r.Stop)

	id, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatal(err)
	}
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
	// Release the pre-lock so the WebSocket resume handshake can attach.
	s.Lock.Unlock()

	h := NewHandler(nil, util.FsIds{}, FeatureOptions{}, r)
	alice := &storage.User{Name: "alice", Storage: st, MaxSessions: 1}
	served := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h.ServeHTTP(w, req, alice)
		close(served)
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:   http.Header{"X-Wsfs-Resume": []string{id}},
		Subprotocols: []string{wsfsprotocol.WSSubprotocol},
	})
	if err != nil {
		t.Fatalf("dial resume: %v", err)
	}
	waitDone(t, served, 2*time.Second, "server takeConn")

	// Ungraceful disconnect triggers hibernation rather than destruction.
	_ = conn.CloseNow()
	waitUntil(t, 2*time.Second, func() bool {
		if s.Lock.TryLock() {
			s.Lock.Unlock()
			return true
		}
		return false
	}, "session hibernation")

	if s.drainingLocks.Load() {
		t.Fatal("drainingLocks was set during hibernation")
	}
	assertOFDLockConflict(t, path, true)
	assertFlockConflict(t, path, true)

	// Clean up by destroying the hibernated session.
	s.Lock.Lock()
	r.destroySession(s)
	assertOFDLockConflict(t, path, false)
	assertFlockConflict(t, path, false)
}

func TestConcurrentCloseFDWithFlockDrainDoesNotUnlockReusedFD(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 1})
	t.Cleanup(r.Stop)

	_, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatal(err)
	}

	pathA := createLockTestFile(t)
	pathB := createLockTestFile(t)

	extA, err := os.OpenFile(pathA, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer extA.Close()
	if err := setFlock(int(extA.Fd()), wsfsprotocol.FILELOCK_WRITELOCK, false); err != nil {
		t.Fatal(err)
	}

	fdA, rawFD := openSessionFD(t, s, pathA)

	// Start a blocking flock waiter on fdA (underlying OS descriptor rawFD).
	started, waiterDone := startLockWaiter(s, 1, fdA, flockInfo(wsfsprotocol.FILELOCK_WRITELOCK))
	waitDone(t, started, time.Second, "flock waiter start")
	ensureStillBlocked(t, waiterDone, 50*time.Millisecond, "flock waiter on fileA")

	// Concurrently close fdA via cmdClose (runs on cmdGroup) while the waiter
	// is still blocked inside flock(rawFD, LOCK_EX).
	var closeWG sync.WaitGroup
	closeWG.Add(1)
	s.cmdGroup.Go(func() error {
		defer closeWG.Done()
		s.cmdClose(2, wsfsprotocol.CmdCloseStruct{FD: fdA})
		return nil
	})
	closeWG.Wait()

	// Reuse the exact OS descriptor number rawFD for an unrelated fileB and
	// hold an exclusive flock on fileB through it.
	fileB, err := os.OpenFile(pathB, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if int(fileB.Fd()) != rawFD {
		if err := unix.Dup2(int(fileB.Fd()), rawFD); err != nil {
			_ = fileB.Close()
			t.Fatalf("dup2 to reuse fd %d: %v", rawFD, err)
		}
		_ = fileB.Close()
		defer syscall.Close(rawFD)
	} else {
		defer fileB.Close()
	}
	if err := setFlock(rawFD, wsfsprotocol.FILELOCK_WRITELOCK, false); err != nil {
		t.Fatalf("lock reused fd for fileB: %v", err)
	}
	assertFlockConflict(t, pathB, true)

	// Begin permanent session destruction.
	destroyDone := make(chan struct{})
	go func() {
		r.destroySession(s)
		close(destroyDone)
	}()

	waitUntil(t, 2*time.Second, func() bool {
		return s.drainingLocks.Load()
	}, "drainingLocks set")

	// Release extA so the waiter wakes up with err == nil on fileA's old
	// description. Because fdA is no longer in s.fds, it must NOT unlock
	// rawFD (which now refers to fileB).
	if err := setFlock(int(extA.Fd()), wsfsprotocol.FILELOCK_UNLOCK, false); err != nil {
		t.Fatal(err)
	}

	waitDone(t, waiterDone, 2*time.Second, "flock waiter exit")
	waitDone(t, destroyDone, 2*time.Second, "session destruction")

	// fileB's lock on the reused FD must remain intact.
	assertFlockConflict(t, pathB, true)
}
