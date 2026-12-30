package webdav

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestOptionsAndAllow(t *testing.T) {
	h, user, dir := newTestHandler(t)
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dir"), 0700); err != nil {
		t.Fatal(err)
	}
	const writes = ", DELETE, PROPPATCH, COPY, MOVE"
	for _, tc := range []struct {
		path              string
		readOnly, webui   bool
		allow, disallowed string
	}{
		{"/file", false, false, "OPTIONS, GET, HEAD, PROPFIND" + writes + ", PUT, PATCH", "MKCOL"},
		{"/file", true, false, "OPTIONS, GET, HEAD, PROPFIND", ""},
		{"/dir/", false, false, "OPTIONS, PROPFIND" + writes, "GET"},
		{"/dir", false, true, "OPTIONS, PROPFIND" + writes, "HEAD"},
		{"/dir/", false, true, "OPTIONS, PROPFIND" + writes + ", GET, HEAD", "MKCOL"},
		{"/dir/", true, true, "OPTIONS, PROPFIND, GET, HEAD", ""},
		{"/dir", true, false, "OPTIONS, PROPFIND", "GET"},
		{"/missing", false, false, "OPTIONS, PUT, MKCOL", ""},
		{"/missing", true, false, "OPTIONS", ""},
		{"/missing/", false, false, "OPTIONS, MKCOL", "PUT"},
		{"/missing/", true, false, "OPTIONS", ""},
	} {
		user.ReadOnly = tc.readOnly
		h.enableWebui = tc.webui
		check := func(method string, want int, key, value string) {
			t.Helper()
			req := httptest.NewRequest(method, tc.path, nil)
			if key != "" {
				req.Header.Set(key, value)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req, user)
			if rec.Code != want || rec.Header().Get("Allow") != tc.allow {
				t.Fatalf("%s %+v %s: %d %v", method, tc, key, rec.Code, rec.Header())
			}
			patch := ""
			if !tc.readOnly && tc.path == "/file" {
				patch = sabredavPartialUpdateContentType
			}
			if rec.Header().Get("Accept-Patch") != patch {
				t.Fatal(rec.Header())
			}
		}
		for key, value := range map[string]string{
			"":                    "",
			"If":                  "(<urn:uuid:absent>)",
			"If-Match":            `"bad"`,
			"If-None-Match":       "*",
			"If-Unmodified-Since": "Thu, 01 Jan 1970 00:00:00 GMT",
		} {
			check("OPTIONS", 200, key, value)
		}
		if tc.disallowed != "" {
			check(tc.disallowed, 405, "", "")
		}
	}
}

func TestCopyMoveFailures(t *testing.T) {
	for _, method := range []string{"COPY", "MOVE"} {
		t.Run(method, func(t *testing.T) {
			send, _ := conditionClient(t, false)
			send("PUT", "/source", "source", 201)
			send("PUT", "/target", "target", 201)
			send("MKCOL", "/dir", "", 201)
			send("PUT", "/dir/keep", "keep", 201)
			for _, tc := range []struct {
				src, dst string
				status   int
			}{
				{"/source", "/bad%zz", 400},
				{"/source", "/source", 403},
				{"/dir/", "/dir", 403},
				{"/dir", "/dir/", 403},
				{"/absent", "/target", 404},
				{"/source", "/missing/file", 409},
				{"/dir/", "/missing/dir/", 409},
			} {
				send(method, tc.src, "", tc.status, "Destination", tc.dst)
				send(method, tc.src, "", tc.status, "Destination", tc.dst, "If-Match", `"bad"`)
			}
			send(method, "/absent", "", 404, "Destination", "/target", "Overwrite", "T")
			send(method, "/source", "", 412, "Destination", "/target", "If-Match", `"bad"`)
			for path, want := range map[string]string{"/source": "source", "/target": "target", "/dir/keep": "keep"} {
				if got := send("GET", path, "", 200).Body.String(); got != want {
					t.Fatalf("%s changed to %q", path, got)
				}
			}
			send(method, "/dir/", "", 201, "Destination", "/new/")
			if got := send("GET", "/new/keep", "", 200).Body.String(); got != "keep" {
				t.Fatal(got)
			}
		})
	}
}

func TestCreationPrecedence(t *testing.T) {
	send, _ := conditionClient(t, false)
	send("MKCOL", "/dir", "", 201)
	send("PUT", "/dir", "", 405, "If-None-Match", "*")
	rec := send("MKCOL", "/dir", "", 405, "If-None-Match", "*")
	if rec.Header().Get("Allow") == "" {
		t.Fatal("missing Allow")
	}
	for _, method := range []string{"MKCOL", "PUT"} {
		send(method, "/missing/new", "", 409, "If-Match", "*")
	}
}

func TestNonDirectoryAncestor(t *testing.T) {
	send, _ := conditionClient(t, false)
	send("PUT", "/file", "keep", 201)
	for _, headers := range [][]string{nil, {"If-Match", "*"}, {"If-None-Match", "*"}} {
		send("MKCOL", "/file/", "", 405, headers...)
		send("PUT", "/file/", "", 405, headers...)
		for _, path := range []string{"/file/a", "/file/a/b"} {
			for _, method := range []string{"PUT", "MKCOL"} {
				send(method, path, "", 409, headers...)
			}
			for _, method := range []string{"PROPFIND", "DELETE", "PATCH", "OPTIONS"} {
				send(method, path, "", 404, headers...)
			}
			for _, method := range []string{"COPY", "MOVE"} {
				send(method, path, "", 404, append([]string{"Destination", "/new"}, headers...)...)
				send(method, "/file", "", 409, append([]string{"Destination", path}, headers...)...)
			}
		}
	}
	if got := send("GET", "/file", "", 200).Body.String(); got != "keep" {
		t.Fatalf("ancestor changed: %q", got)
	}
}

func TestStorageRootDestination(t *testing.T) {
	send, _ := conditionClient(t, false)
	send("PUT", "/file", "keep", 201)
	for _, method := range []string{"COPY", "MOVE"} {
		send(method, "/file", "", 403, "Destination", "/")
		send(method, "/file", "", 403, "Destination", "http://example.com/", "Overwrite", "T")
	}
	for _, method := range []string{"PUT", "MKCOL"} {
		send(method, "/", "", 405, "If-Match", `"bad"`)
	}
	if got := send("GET", "/file", "", 200).Body.String(); got != "keep" {
		t.Fatalf("source changed: %q", got)
	}
}

func TestPutDanglingSymlink(t *testing.T) {
	send, dir := conditionClient(t, false)
	link := filepath.Join(dir, "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	send("PUT", "/link", "data", 409)
	if dest, err := os.Readlink(link); err != nil || dest != "missing" {
		t.Fatalf("link changed: %q, %v", dest, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("expected absent link target, got %v", err)
	}
}

func TestMoveDirectorySymlinkHref(t *testing.T) {
	send, dir := conditionClient(t, false)
	send("MKCOL", "/folder", "", 201)
	send("PUT", "/folder/keep", "data", 201)
	if err := os.Symlink("folder", filepath.Join(dir, "linked")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	items := parseResponses(t, send("PROPFIND", "/", "", 207, "Depth", "1").Body.String())
	link, ok := items["/linked/"]
	if !ok {
		t.Fatalf("missing collection href: %v", items)
	}
	send("PUT", "/keep", "original", 201)
	send("MOVE", link.Href, "", 403, "Destination", "/keep/")
	if got := send("GET", "/keep", "", 200).Body.String(); got != "original" {
		t.Fatalf("file replaced: %q", got)
	}
	send("MOVE", link.Href, "", 201, "Destination", "/renamed/")
	if target, err := os.Readlink(filepath.Join(dir, "renamed")); err != nil || target != "folder" {
		t.Fatalf("moved link = %q, %v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "linked")); !os.IsNotExist(err) {
		t.Fatalf("source still present: %v", err)
	}
	if got := send("GET", "/folder/keep", "", 200).Body.String(); got != "data" {
		t.Fatalf("target changed: %q", got)
	}
}

func TestMoveSymlinkConditions(t *testing.T) {
	send, dir := conditionClient(t, false)
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	send("PUT", "/source", "keep", 201)
	send("MOVE", "/source", "", 412, "Destination", "/link", "Overwrite", "F")
	send("MOVE", "/link", "", 412, "Destination", "/moved", "If-Match", "*")
	send("MOVE", "/link", "", 201, "Destination", "/moved")
	if target, err := os.Readlink(filepath.Join(dir, "moved")); err != nil || target != "target" {
		t.Fatalf("moved link = %q, %v", target, err)
	}
	send("PUT", "/target", "data", 201)
	tag := send("GET", "/moved", "", 200).Header().Get("ETag")
	send("MOVE", "/moved", "", 412, "Destination", "/final", "If-Match", `"bad"`)
	send("MOVE", "/moved", "", 201, "Destination", "/final", "If-Match", tag)
	if target, err := os.Readlink(filepath.Join(dir, "final")); err != nil || target != "target" {
		t.Fatalf("final link = %q, %v", target, err)
	}
}

func TestPutCollectionPath(t *testing.T) {
	send, dir := conditionClient(t, false)
	for _, headers := range [][]string{nil, {"If-Match", "*"}, {"Content-Range", "bytes 0-2/*"}} {
		rec := send("PUT", "/missing/", "abc", 405, headers...)
		if allow := rec.Header().Get("Allow"); allow != "OPTIONS, MKCOL" {
			t.Fatalf("Allow = %q", allow)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("unexpected PUT result: %v", err)
	}
	send("MKCOL", "/missing/", "", 201)
}
