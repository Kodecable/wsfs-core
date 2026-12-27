package wsfs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
	"github.com/rs/zerolog/log"
)

func testStorage(t *testing.T) *storage.Storage {
	t.Helper()
	st, err := storage.NewStorage(&config.Storage{Path: t.TempDir()})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	return st
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func waitForSessionRemoval(t *testing.T, r *SessionRegistry, id string) {
	t.Helper()
	waitUntil(t, 2*time.Second, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		_, exists := r.sessions[id]
		return !exists
	}, "session removal")
}

func TestSessionRegistryGlobalAndUserLimits(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 3})
	t.Cleanup(r.Stop)

	_, sA1, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("alice #1: %v", err)
	}
	// Newly created session must be pre-locked so CollectInactiveSessions
	// cannot race with the initial handshake.
	if sA1.Lock.TryLock() {
		sA1.Lock.Unlock()
		t.Fatal("newSession returned an unlocked session")
	}

	_, sA2, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("alice #2: %v", err)
	}

	// Per-user limit reached for alice, while global limit (3) still has room.
	if _, _, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrUserSessionLimitReached) {
		t.Fatalf("alice #3 err = %v, want ErrUserSessionLimitReached", err)
	}

	// Another user can take the remaining global slot.
	_, sB1, err := r.newSession("bob", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("bob #1: %v", err)
	}

	// Global limit reached even for a user with remaining personal quota.
	if _, _, err := r.newSession("bob", 2, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
		t.Fatalf("bob #2 err = %v, want ErrGlobalSessionLimitReached", err)
	}
	if _, _, err := r.newSession("charlie", 0, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
		t.Fatalf("charlie #1 err = %v, want ErrGlobalSessionLimitReached", err)
	}

	// Deleting a session frees both global and user quotas; double delete is a no-op.
	r.destroySession(sA1)
	r.destroySession(sA1)

	_, sA3, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("alice after destroySession: %v", err)
	}
	sA3.Lock.Unlock()

	r.destroySession(sA2)
	r.destroySession(sB1)
}

func TestSessionRegistryInactiveCollectionFreesQuota(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 2})
	t.Cleanup(r.Stop)

	idActive, sActive, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("active session: %v", err)
	}
	// Keep sActive.Lock held to simulate a running connection.
	defer sActive.Lock.Unlock()

	idHibernated, sHibernated, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("hibernated session: %v", err)
	}
	// Release Lock to simulate a hibernated session.
	sHibernated.Lock.Unlock()

	// Both active and hibernated sessions count toward the limit.
	if _, _, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
		t.Fatalf("expected limit reached with hibernated session, got %v", err)
	}

	for range sessionInactiveMaxCount {
		r.collectInactiveOnce()
	}

	waitForSessionRemoval(t, r, idHibernated)
	if r.getSession(idActive) == nil {
		t.Fatal("active session was unexpectedly collected")
	}

	// Quota should now allow one more session.
	_, sNew, err := r.newSession("alice", 2, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("newSession after inactive collection: %v", err)
	}
	sNew.Lock.Unlock()
}

type sessionTestLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *sessionTestLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *sessionTestLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestBlockedSessionDestruction(t *testing.T) {
	st := testStorage(t)
	synctest.Test(t, func(t *testing.T) {
		r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 2})
		defer r.Stop()
		id, s, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		defer func() {
			if release != nil {
				close(release)
			}
		}()
		s.reliableGroup.Go(func() error { <-release; return nil })
		s.Lock.Unlock()

		var logs sessionTestLog
		old := log.Logger
		log.Logger = old.Output(&logs)
		defer func() { log.Logger = old }()
		for range sessionInactiveMaxCount {
			r.collectInactiveOnce()
		}
		synctest.Wait()
		if r.getSession(id) != nil || s.Lock.TryLock() {
			t.Fatal("destroying session can still be resumed")
		}
		if _, _, err := r.newSession("alice", 1, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrUserSessionLimitReached) {
			t.Fatalf("user quota released too early: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Wsfs-Resume", id)
		rec := httptest.NewRecorder()
		NewHandler(nil, util.FsIds{}, FeatureOptions{}, r).ServeHTTP(rec, req, &storage.User{Name: "alice", Storage: st})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("resume status = %d, want 400", rec.Code)
		}

		time.Sleep(119 * time.Second)
		synctest.Wait()
		if strings.Count(logs.String(), "Destroying session") != 1 || strings.Contains(logs.String(), "Session destroyed") || strings.Contains(logs.String(), "120 seconds") {
			t.Fatalf("unexpected logs before deadline: %s", logs.String())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if strings.Count(logs.String(), "120 seconds") != 1 {
			t.Fatalf("missing warning at deadline: %s", logs.String())
		}

		otherID, other, err := r.newSession("bob", 1, st, util.FsIds{}, FeatureOptions{})
		if err != nil {
			t.Fatal(err)
		}
		other.Lock.Unlock()
		if _, _, err := r.newSession("charlie", 0, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
			t.Fatalf("global quota released too early: %v", err)
		}
		for range sessionInactiveMaxCount {
			r.collectInactiveOnce()
		}
		synctest.Wait()
		if _, exists := r.sessions[otherID]; exists || len(r.sessions) != 1 {
			t.Fatal("blocked cleanup interfered with another session")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if strings.Count(logs.String(), "120 seconds") != 1 || strings.Count(logs.String(), "Session destroyed") != 1 {
			t.Fatalf("repeated warning or premature completion: %s", logs.String())
		}
		close(release)
		synctest.Wait()
		release = nil
		if len(r.sessions) != 0 || len(r.userCounts) != 0 || strings.Count(logs.String(), "Session destroyed") != 2 {
			t.Fatalf("cleanup did not finish: %s", logs.String())
		}
	})
}

func TestSessionRegistryReconfigureLimits(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 3})
	t.Cleanup(r.Stop)

	id1, s1, err := r.newSession("alice", 0, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("session #1: %v", err)
	}

	id2, s2, err := r.newSession("bob", 0, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("session #2: %v", err)
	}

	// Lowering global limit below current count keeps existing sessions alive
	// but rejects new ones until count drops below the new limit.
	r.Reconfigure(config.WSFS{Enable: true, MaxSessions: 1})
	if r.getSession(id1) == nil || r.getSession(id2) == nil {
		t.Fatal("Reconfigure unexpectedly removed existing sessions")
	}
	if _, _, err := r.newSession("charlie", 0, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
		t.Fatalf("after lowering limit, err = %v, want ErrGlobalSessionLimitReached", err)
	}

	// Deleting one leaves 1 session, still at limit 1.
	r.destroySession(s1)
	if _, _, err := r.newSession("charlie", 0, st, util.FsIds{}, FeatureOptions{}); !errors.Is(err, ErrGlobalSessionLimitReached) {
		t.Fatalf("at new limit 1, err = %v, want ErrGlobalSessionLimitReached", err)
	}

	// Raising limit (or setting 0 = unlimited) allows creating sessions again.
	r.Reconfigure(config.WSFS{Enable: true, MaxSessions: 0})
	_, s3, err := r.newSession("charlie", 0, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("after setting unlimited, err = %v", err)
	}
	s3.Lock.Unlock()
	r.destroySession(s2)
}

func TestSessionRegistryConcurrentLimits(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 10})
	t.Cleanup(r.Stop)

	const workers = 32
	var created atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			if _, s, err := r.newSession("alice", 6, st, util.FsIds{}, FeatureOptions{}); err == nil {
				s.Lock.Unlock()
				created.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := created.Load(); got != 6 {
		t.Fatalf("concurrent created = %d, want 6", got)
	}
}

func TestHandlerSessionLimitReturns429AndRollbackOnUpgradeFailure(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 2})
	t.Cleanup(r.Stop)

	h := NewHandler(nil, util.FsIds{}, FeatureOptions{}, r)
	alice := &storage.User{Name: "alice", Storage: st, MaxSessions: 1}
	bob := &storage.User{Name: "bob", Storage: st, MaxSessions: 2}

	// A failed WebSocket upgrade must roll back the newly created session so it
	// does not leak quota.
	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, alice)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d hit 429 after previous upgrade failure; quota leaked", i+1)
		}
	}

	// Occupy alice's single slot directly (hibernated).
	idA, sA, err := r.newSession(alice.Name, alice.MaxSessions, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("seed alice session: %v", err)
	}
	sA.Lock.Unlock()

	// Next new session for alice must return 429 Too Many Requests.
	{
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, alice)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("alice over user limit status = %d, want %d", rec.Code, http.StatusTooManyRequests)
		}
	}

	// Occupy the remaining global slot with bob.
	_, sB, err := r.newSession(bob.Name, bob.MaxSessions, st, util.FsIds{}, FeatureOptions{})
	if err != nil {
		t.Fatalf("seed bob session: %v", err)
	}
	sB.Lock.Unlock()

	// Next new session for bob hits global limit and must also return 429.
	{
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, bob)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("bob over global limit status = %d, want %d", rec.Code, http.StatusTooManyRequests)
		}
	}

	// Resuming alice's existing session must not be rejected with 429 even when
	// both global and user limits are full, and a failed upgrade on resume must
	// not delete the existing session.
	{
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Wsfs-Resume", idA)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, alice)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("resume returned 429 when limits were full")
		}
		if r.getSession(idA) == nil {
			t.Fatal("failed upgrade on resume unexpectedly deleted existing session")
		}
	}
}

func TestHandlerWebSocketLifecycleLimitsResumeAndBadSubprotocol(t *testing.T) {
	st := testStorage(t)
	r := NewSessionRegistry(config.WSFS{Enable: true, MaxSessions: 2})
	t.Cleanup(r.Stop)

	h := NewHandler(nil, util.FsIds{}, FeatureOptions{}, r)
	users := map[string]*storage.User{
		"alice": {Name: "alice", Storage: st, MaxSessions: 1},
		"bob":   {Name: "bob", Storage: st, MaxSessions: 2},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		u := users[req.Header.Get("X-Test-User")]
		if u == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, req, u)
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	dial := func(user, resumeID string, subprotocols []string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hdr := http.Header{"X-Test-User": []string{user}}
		if resumeID != "" {
			hdr.Set("X-Wsfs-Resume", resumeID)
		}
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPHeader:   hdr,
			Subprotocols: subprotocols,
		})
	}

	// 1. Bad subprotocol: server must close the accepted conn and roll back the
	// newly created session without leaking alice's quota.
	badConn, _, err := dial("alice", "", []string{"WSFS/wrong"})
	if err != nil {
		t.Fatalf("dial with bad subprotocol: %v", err)
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _, readErr := badConn.Read(readCtx)
	readCancel()
	if websocket.CloseStatus(readErr) != websocket.StatusProtocolError {
		_ = badConn.CloseNow()
		t.Fatalf("bad subprotocol close status = %v (err=%v), want StatusProtocolError", websocket.CloseStatus(readErr), readErr)
	}
	waitUntil(t, 2*time.Second, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return len(r.sessions) == 0 && len(r.userCounts) == 0
	}, "bad subprotocol session rollback")

	// 2. Successful WebSocket handshake for alice consumes her single slot.
	aliceConn, aliceRsp, err := dial("alice", "", []string{wsfsprotocol.WSSubprotocol})
	if err != nil {
		t.Fatalf("alice dial #1: %v", err)
	}
	aliceID := aliceRsp.Header.Get("X-Wsfs-Resume")
	if aliceID == "" {
		t.Fatal("alice dial #1 did not return X-Wsfs-Resume")
	}

	// Second connection for alice hits per-user limit -> 429.
	if c, rsp, err := dial("alice", "", []string{wsfsprotocol.WSSubprotocol}); err == nil {
		_ = c.CloseNow()
		t.Fatal("alice dial #2 unexpectedly succeeded")
	} else if rsp == nil || rsp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("alice dial #2 status = %v (err=%v), want 429", rsp, err)
	}

	// 3. Ungraceful disconnect hibernates alice's session; quota stays occupied,
	// and resuming alice's session succeeds even while at both user and global limits.
	_ = aliceConn.CloseNow()
	waitUntil(t, 2*time.Second, func() bool {
		s := r.getSession(aliceID)
		if s == nil {
			return false
		}
		if s.Lock.TryLock() {
			s.Lock.Unlock()
			return true
		}
		return false
	}, "alice session hibernation")

	// Bob takes the second (and last) global slot.
	bobConn, _, err := dial("bob", "", []string{wsfsprotocol.WSSubprotocol})
	if err != nil {
		t.Fatalf("bob dial #1: %v", err)
	}
	t.Cleanup(func() { _ = bobConn.CloseNow() })

	// Global limit (2) is now full; new session for bob returns 429.
	if c, rsp, err := dial("bob", "", []string{wsfsprotocol.WSSubprotocol}); err == nil {
		_ = c.CloseNow()
		t.Fatal("bob dial #2 unexpectedly succeeded")
	} else if rsp == nil || rsp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("bob dial #2 status = %v (err=%v), want 429", rsp, err)
	}

	// Alice resumes her hibernated session while both user and global limits are full.
	resumedConn, _, err := dial("alice", aliceID, []string{wsfsprotocol.WSSubprotocol})
	if err != nil {
		t.Fatalf("alice resume while limits full: %v", err)
	}

	// 4. Graceful close destroys alice's session and releases her quota.
	if err := resumedConn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatalf("alice graceful close: %v", err)
	}
	waitForSessionRemoval(t, r, aliceID)

	// Alice can now open a brand new session.
	aliceConn2, _, err := dial("alice", "", []string{wsfsprotocol.WSSubprotocol})
	if err != nil {
		t.Fatalf("alice dial after graceful close: %v", err)
	}
	_ = aliceConn2.Close(websocket.StatusNormalClosure, "done")
	_ = bobConn.Close(websocket.StatusNormalClosure, "done")
}
