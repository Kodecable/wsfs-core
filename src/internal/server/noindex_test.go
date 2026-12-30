package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"wsfs-core/internal/server/config"

	"golang.org/x/crypto/bcrypt"
)

const wantRobotsTxt = "User-agent: *\nDisallow: /\n"

func newNoIndexTestServer(t *testing.T, c config.Server) *Server {
	t.Helper()
	c.Webdav.Enable = true
	srv, err := NewServer(c, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv
}

func noIndexUserConfig(t *testing.T) config.Server {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return config.Server{
		NoIndex:  true,
		Storages: []config.Storage{{Id: "main", Path: t.TempDir()}},
		Users:    []config.User{{Name: "alice", SecretHash: string(hash), Storage: "main"}},
	}
}

func checkNoIndexResponse(t *testing.T, srv *Server, req *http.Request, status int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s status = %d, want %d", req.Method, req.URL, rec.Code, status)
	}
	if got := rec.Result().Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
		t.Fatalf("X-Robots-Tag = %q, want noindex, nofollow", got)
	}
	return rec
}

func checkRobotsTxt(t *testing.T, srv *Server, req *http.Request, want string) {
	t.Helper()
	rec := checkNoIndexResponse(t, srv, req, http.StatusOK)
	header := rec.Result().Header
	if got := header.Get("WWW-Authenticate"); got != "" {
		t.Fatalf("WWW-Authenticate = %q, want empty", got)
	}
	if got := header.Get("Content-Length"); got != strconv.Itoa(len(want)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(want))
	}
	if req.Method == http.MethodHead {
		want = ""
	}
	if got := rec.Body.String(); got != want {
		t.Fatalf("%s body = %q, want %q", req.Method, got, want)
	}
}

func TestDefaultNoIndexEnabled(t *testing.T) {
	if !config.Default.NoIndex {
		t.Fatal("config.Default.NoIndex = false, want true")
	}
}

func TestNoIndexDisabled(t *testing.T) {
	srv := newNoIndexTestServer(t, config.Server{NoIndex: false})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if got := rec.Result().Header.Get("X-Robots-Tag"); got != "" {
		t.Fatalf("X-Robots-Tag = %q, want empty", got)
	}
}

func TestNoIndexAuthFailureAndMustLogin(t *testing.T) {
	srv := newNoIndexTestServer(t, noIndexUserConfig(t))
	for _, tc := range []struct {
		name  string
		setup func(*http.Request)
	}{
		{"no_auth", nil},
		{"bad_header", func(r *http.Request) { r.Header.Set("Authorization", "Basic !!!") }},
		{"unknown_user", func(r *http.Request) { r.SetBasicAuth("bob", "secret") }},
		{"wrong_password", func(r *http.Request) { r.SetBasicAuth("alice", "wrong") }},
		{"anonymous_disabled", func(r *http.Request) { r.SetBasicAuth("anonymous", "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
			if tc.setup != nil {
				tc.setup(req)
			}
			checkRobotsTxt(t, srv, req, wantRobotsTxt)
		})
	}
	checkRobotsTxt(t, srv, httptest.NewRequest(http.MethodHead, "/robots.txt", nil), wantRobotsTxt)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/robots.txt?must-login"},
		{http.MethodGet, "/other.txt"},
		{http.MethodPut, "/robots.txt"},
		{http.MethodDelete, "/robots.txt"},
		{http.MethodOptions, "/robots.txt"},
		{"PROPFIND", "/robots.txt"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := checkNoIndexResponse(t, srv, req, http.StatusUnauthorized)
		if rec.Result().Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s %s missing WWW-Authenticate", tc.method, tc.path)
		}
	}
}

func TestNoIndexAnonymousAndAuthenticatedUser(t *testing.T) {
	c := noIndexUserConfig(t)
	anonDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(anonDir, "robots.txt"), []byte("anonymous"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Storages = append(c.Storages, config.Storage{Id: "anon", Path: anonDir})
	c.Anonymous = config.AnonymousUser{Enable: true, ReadOnly: true, Storage: "anon"}
	srv := newNoIndexTestServer(t, c)

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		checkRobotsTxt(t, srv, httptest.NewRequest(method, "/robots.txt", nil), wantRobotsTxt)
	}
	req := httptest.NewRequest(http.MethodGet, "/robots.txt?must-login", nil)
	checkNoIndexResponse(t, srv, req, http.StatusUnauthorized)

	req = httptest.NewRequest("PROPFIND", "/robots.txt", nil)
	req.Header.Set("Depth", "0")
	checkNoIndexResponse(t, srv, req, http.StatusMultiStatus)

	req = httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	req.SetBasicAuth("alice", "secret")
	checkNoIndexResponse(t, srv, req, http.StatusNotFound)

	if err := os.WriteFile(filepath.Join(c.Storages[0].Path, "robots.txt"), []byte("alice"), 0o600); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	req.SetBasicAuth("alice", "secret")
	checkRobotsTxt(t, srv, req, "alice")
}

func TestNoIndexCustomRobotsTxt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "robots.txt")
	const custom = "User-agent: Googlebot\nDisallow: /private/\n"
	if err := os.WriteFile(path, []byte(custom), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := newNoIndexTestServer(t, config.Server{
		NoIndex: true,
		Webdav:  config.Webdav{Webui: config.Webui{Enable: true, CustomResources: dir}},
	})
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		checkRobotsTxt(t, srv, httptest.NewRequest(method, "/robots.txt", nil), custom)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	checkRobotsTxt(t, srv, httptest.NewRequest(http.MethodGet, "/robots.txt", nil), wantRobotsTxt)
	checkRobotsTxt(t, srv, httptest.NewRequest(http.MethodHead, "/robots.txt", nil), wantRobotsTxt)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	checkRobotsTxt(t, srv, httptest.NewRequest(http.MethodGet, "/robots.txt", nil), wantRobotsTxt)
}

func TestNoIndexProxyAuth(t *testing.T) {
	srv := newNoIndexTestServer(t, config.Server{
		NoIndex:   true,
		ProxyAuth: config.ProxyAuth{Enable: true},
	})
	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	checkNoIndexResponse(t, srv, req, http.StatusUnauthorized)

	req = httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	setProxyHeaders(req.Header, "alice", t.TempDir(), "true", "0")
	checkNoIndexResponse(t, srv, req, http.StatusNotFound)
}
