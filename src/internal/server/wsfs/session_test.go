package wsfs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
)

func newTestSession(t *testing.T) *session {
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

func waitDone(t *testing.T, ch <-chan struct{}, timeout time.Duration, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func resumeTestSession(t *testing.T, s *session) *websocket.Conn {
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

func hibernateTestSession(t *testing.T, s *session, conn *websocket.Conn) {
	t.Helper()
	// Ungraceful disconnect triggers hibernation rather than destruction.
	_ = conn.CloseNow()
	// Reclaim the session lock for destroySession.
	waitUntil(t, 2*time.Second, s.Lock.TryLock, "session hibernation")
}

func newConnectedTestSession(t *testing.T) (*session, *websocket.Conn) {
	t.Helper()
	s := newTestSession(t)
	conn := resumeTestSession(t, s)
	t.Cleanup(func() { hibernateTestSession(t, s, conn) })
	return s, conn
}

func readTestResponse(t *testing.T, conn *websocket.Conn, mark uint8) (uint8, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, msg, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg) < 2 || msg[0] != mark {
		t.Fatalf("invalid response for mark %d: %x", mark, msg)
	}
	return msg[1], msg[2:]
}
