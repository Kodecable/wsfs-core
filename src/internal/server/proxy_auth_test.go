package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/wsfs"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
)

func TestNewServerProxyAuthMutualExclusion(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		name string
		conf config.Server
	}{
		{
			name: "with users",
			conf: config.Server{
				ProxyAuth: config.ProxyAuth{Enable: true},
				Users:     []config.User{{Name: "alice", Storage: "main"}},
			},
		},
		{
			name: "with anonymous",
			conf: config.Server{
				ProxyAuth: config.ProxyAuth{Enable: true},
				Anonymous: config.AnonymousUser{Enable: true, Storage: "main"},
			},
		},
		{
			name: "with storages",
			conf: config.Server{
				ProxyAuth: config.ProxyAuth{Enable: true},
				Storages:  []config.Storage{{Id: "main", Path: dir}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewServer(tc.conf, nil); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func newProxyAuthTestServer(t *testing.T, percentEncodedPath bool) *Server {
	t.Helper()
	wsfsCfg := config.WSFS{Enable: true}
	reg := wsfs.NewSessionRegistry(wsfsCfg)
	t.Cleanup(reg.Stop)

	srv, err := NewServer(config.Server{
		Webdav:    config.Webdav{Enable: true},
		WSFS:      wsfsCfg,
		ProxyAuth: config.ProxyAuth{Enable: true, PercentEncodedPath: percentEncodedPath},
	}, reg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv
}

func setProxyHeaders(h http.Header, name, path, readOnly, maxSessions string) {
	h.Set(headerProxyAuthUserName, name)
	h.Set(headerProxyAuthUserPath, path)
	h.Set(headerProxyAuthUserReadOnly, readOnly)
	h.Set(headerProxyAuthUserMaxSessions, maxSessions)
}

func TestProxyAuthHeaderValidation(t *testing.T) {
	dir := t.TempDir()
	srv := newProxyAuthTestServer(t, false)

	allHeaders := []string{
		headerProxyAuthUserName,
		headerProxyAuthUserPath,
		headerProxyAuthUserReadOnly,
		headerProxyAuthUserMaxSessions,
	}

	// Missing any required header -> 401 without WWW-Authenticate.
	for _, missing := range allHeaders {
		t.Run("missing_"+missing, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			setProxyHeaders(req.Header, "alice", dir, "false", "0")
			req.Header.Del(missing)
			// Basic auth must not be accepted as fallback.
			req.SetBasicAuth("alice", "secret")

			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != "" {
				t.Fatalf("WWW-Authenticate = %q, want empty", got)
			}
		})
	}

	// Duplicate any required header -> 400.
	for _, dup := range allHeaders {
		t.Run("duplicate_"+dup, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			setProxyHeaders(req.Header, "alice", dir, "false", "0")
			req.Header.Add(dup, req.Header.Get(dup))

			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
		})
	}

	// Invalid field values -> 400.
	invalidCases := []struct {
		name        string
		user        string
		path        string
		readOnly    string
		maxSessions string
	}{
		{"empty_name", "", dir, "false", "0"},
		{"control_char_name", "alice\nbob", dir, "false", "0"},
		{"empty_path", "alice", "", "false", "0"},
		{"relative_path", "alice", "relative/dir", "false", "0"},
		{"parent_ref_path", "alice", filepath.Join(dir, "a") + string(filepath.Separator) + ".." + string(filepath.Separator) + "b", "false", "0"},
		{"invalid_readonly", "alice", dir, "yes", "0"},
		{"empty_readonly", "alice", dir, "", "0"},
		{"invalid_max_sessions", "alice", dir, "false", "abc"},
		{"negative_max_sessions", "alice", dir, "false", "-1"},
		{"overflow_max_sessions", "alice", dir, "false", "4294967296"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			setProxyHeaders(req.Header, tc.user, tc.path, tc.readOnly, tc.maxSessions)

			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
		})
	}
}

func TestProxyAuthWebDAVReadAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("world"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	srv := newProxyAuthTestServer(t, false)

	// ReadOnly user can GET.
	req := httptest.NewRequest(http.MethodGet, "/hello.txt", nil)
	setProxyHeaders(req.Header, "alice", dir, "true", "0")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); body != "world" {
		t.Fatalf("GET body = %q, want %q", body, "world")
	}

	// ReadOnly user cannot PUT.
	req = httptest.NewRequest(http.MethodPut, "/new.txt", strings.NewReader("data"))
	setProxyHeaders(req.Header, "alice", dir, "true", "0")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("PUT readonly status = %d, want 403", rec.Code)
	}

	// Writable user can PUT.
	req = httptest.NewRequest(http.MethodPut, "/new.txt", strings.NewReader("data"))
	setProxyHeaders(req.Header, "alice", dir, "false", "0")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT writable status = %d, want 201", rec.Code)
	}
	got, err := os.ReadFile(filepath.Join(dir, "new.txt"))
	if err != nil || string(got) != "data" {
		t.Fatalf("read new.txt = %q, err=%v", string(got), err)
	}
}

func TestProxyAuthPathEncodingSwitch(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "目录 + space")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	// Raw mode: UTF-8 path works directly; percent-encoded path is NOT decoded.
	rawSrv := newProxyAuthTestServer(t, false)
	req := httptest.NewRequest(http.MethodGet, "/a.txt", nil)
	setProxyHeaders(req.Header, "alice", sub, "true", "0")
	rec := httptest.NewRecorder()
	rawSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("raw mode status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Percent-encoded mode: decodes %XX and preserves literal '+'.
	encodedPath := (&url.URL{Path: sub}).EscapedPath()
	pctSrv := newProxyAuthTestServer(t, true)
	req = httptest.NewRequest(http.MethodGet, "/a.txt", nil)
	setProxyHeaders(req.Header, "alice", encodedPath, "true", "0")
	rec = httptest.NewRecorder()
	pctSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("percent mode status=%d body=%q (encoded=%q)", rec.Code, rec.Body.String(), encodedPath)
	}

	// Percent-encoded mode rejects malformed escape sequences.
	req = httptest.NewRequest(http.MethodGet, "/a.txt", nil)
	setProxyHeaders(req.Header, "alice", "/tmp/%ZZ", "true", "0")
	rec = httptest.NewRecorder()
	pctSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid percent escape status=%d, want 400", rec.Code)
	}
}

func TestProxyAuthWSFSSessionLimitsAndResume(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	srv := newProxyAuthTestServer(t, false)

	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	dial := func(name, path, readOnly, maxSessions, resumeId string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hdr := http.Header{}
		setProxyHeaders(hdr, name, path, readOnly, maxSessions)
		if resumeId != "" {
			hdr.Set("X-Wsfs-Resume", resumeId)
		}
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPHeader:   hdr,
			Subprotocols: []string{wsfsprotocol.WSSubprotocol},
		})
	}

	// ReadOnly user is rejected by WSFS handshake.
	if c, rsp, err := dial("alice", dir1, "true", "1", ""); err == nil {
		_ = c.CloseNow()
		t.Fatal("readonly WSFS dial unexpectedly succeeded")
	} else if rsp == nil || rsp.StatusCode != http.StatusForbidden {
		t.Fatalf("readonly WSFS status = %v (err=%v), want 403", rsp, err)
	}

	// First session succeeds and returns a resume ID.
	c1, rsp1, err := dial("alice", dir1, "false", "1", "")
	if err != nil {
		t.Fatalf("dial #1: %v", err)
	}
	resumeId := rsp1.Header.Get("X-Wsfs-Resume")
	if resumeId == "" {
		_ = c1.CloseNow()
		t.Fatal("missing X-Wsfs-Resume response header")
	}

	// Second session exceeds MaxSessions=1 -> 429.
	if c2, rsp2, err := dial("alice", dir1, "false", "1", ""); err == nil {
		_ = c2.CloseNow()
		t.Fatal("dial #2 unexpectedly succeeded")
	} else if rsp2 == nil || rsp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("dial #2 status = %v (err=%v), want 429", rsp2, err)
	}

	// Drop connection abnormally so session hibernates, then resume with a
	// different X-Wsfs-User-Path (expected to succeed and keep the old Storage).
	_ = c1.CloseNow()
	var resumed *websocket.Conn
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, rsp, err := dial("alice", dir2, "false", "1", resumeId)
		if err == nil {
			resumed = c
			break
		}
		if rsp != nil && rsp.StatusCode == http.StatusPreconditionFailed && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		var body string
		if rsp != nil && rsp.Body != nil {
			b, _ := io.ReadAll(rsp.Body)
			body = string(b)
		}
		t.Fatalf("resume failed: err=%v status=%v body=%q", err, rsp, body)
	}
	_ = resumed.Close(websocket.StatusNormalClosure, "done")
}
