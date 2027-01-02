package webdav

import (
	"encoding/xml"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"wsfs-core/internal/server/webdav/templates"
)

type davResponse struct {
	Href     string `xml:"DAV: href"`
	Status   string `xml:"DAV: status"`
	Propstat *struct {
		Prop   *struct{} `xml:"DAV: prop"`
		Status string    `xml:"DAV: status"`
	} `xml:"DAV: propstat"`
}

func parseResponses(t *testing.T, body string) map[string]davResponse {
	t.Helper()
	var doc struct {
		XMLName xml.Name      `xml:"DAV: multistatus"`
		Items   []davResponse `xml:"DAV: response"`
	}
	if err := xml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	items := make(map[string]davResponse)
	for _, item := range doc.Items {
		if _, ok := items[item.Href]; ok {
			t.Fatalf("duplicate href %q: %s", item.Href, body)
		}
		if item.Status != "" {
			if item.Propstat != nil {
				t.Fatalf("resource error with propstat: %s", body)
			}
		} else if item.Propstat == nil || item.Propstat.Prop == nil || item.Propstat.Status != "HTTP/1.1 200 OK" {
			t.Fatalf("bad propstat: %s", body)
		}
		items[item.Href] = item
	}
	return items
}

func TestPropfindHref(t *testing.T) {
	// Use a real FileInfo but synthetic names, including characters forbidden on Windows.
	fi, err := os.Stat("propfind_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, raw string }{
		{"/a b", "/a%20b"},
		{"/a&b", "/a&amp;b"},
		{"/a<b", "/a%3Cb"},
		{"/a>b", "/a%3Eb"},
		{`/quote"`, "/quote%22"},
		{"/apost'", "/apost%27"},
		{"/a#b", "/a%23b"},
		{"/a?b", "/a%3Fb"},
		{"/a%20b", "/a%2520b"},
		{"/中文", "/%E4%B8%AD%E6%96%87"},
		{"/a/b/c", "/a/b/c"},
		{"/a&b/c&d", "/a&amp;b/c&amp;d"},
	} {
		for _, item := range []string{
			templates.PropfindItemOKResponse(tc.name, fi, "", binaryContentType, 0, 0),
			templates.PropfindItemBadResponse(tc.name, false, "HTTP/1.1 403 Forbidden"),
		} {
			if !strings.Contains(item, "<D:href>"+tc.raw+"</D:href>") {
				t.Errorf("want %s in %s", tc.raw, item)
			}
			items := parseResponses(t, templates.PropfindBegin()+item+templates.PropfindEnd())
			if len(items) != 1 {
				t.Fatal(item)
			}
			for href := range items {
				if name, err := url.PathUnescape(href); err != nil || name != tc.name {
					t.Errorf("href %q decoded to %q, %v", href, name, err)
				}
			}
		}
	}
}

func TestPropfindWalk(t *testing.T) {
	h, user, dir := newTestHandler(t)
	if err := os.Mkdir(filepath.Join(dir, "a&b"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a&b", "x %20"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	const file = "/a&b/x%20%2520"
	for _, tc := range []struct {
		path, depth string
		want        []string
	}{
		{"/", "1", []string{"/", "/a&b/"}},
		{"/a&b", "0", []string{"/a&b/"}},
		{"/a&b/", "1", []string{"/a&b/", file}},
		{file, "1", []string{file}},
		{file, "infinity", []string{file}},
		{"/", "infinity", []string{"/", "/a&b/", file}},
	} {
		h.allowPropfindInfDepth = true
		req := httptest.NewRequest("PROPFIND", tc.path, nil)
		req.Header.Set("Depth", tc.depth)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, user)
		if rec.Code != 207 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/xml") {
			t.Fatal(rec.Result())
		}
		items := parseResponses(t, rec.Body.String())
		if len(items) != len(tc.want) {
			t.Fatal(rec.Body.String())
		}
		for _, href := range tc.want {
			if item, ok := items[href]; !ok || item.Status != "" {
				t.Fatalf("want %q in %s", href, rec.Body.String())
			}
		}
	}
	h.allowPropfindInfDepth = false
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("PROPFIND", "/a&b", nil), user)
	var doc struct {
		XMLName xml.Name  `xml:"DAV: error"`
		Finite  *struct{} `xml:"DAV: propfind-finite-depth"`
	}
	if rec.Code != 403 || xml.Unmarshal(rec.Body.Bytes(), &doc) != nil || doc.Finite == nil {
		t.Fatal(rec.Body.String())
	}
}

func TestPropfindUnreadableDirectory(t *testing.T) {
	send, dir := conditionClient(t, false)
	path := filepath.Join(dir, "closed")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Skip(err)
	}
	defer os.Chmod(path, 0700)
	if f, err := os.Open(path); err == nil {
		f.Close()
		t.Skip("process can open mode 000 directories")
	} else if !os.IsPermission(err) {
		t.Fatal(err)
	}
	rec := send("PROPFIND", "/closed", "", 207, "Depth", "1")
	items := parseResponses(t, rec.Body.String())
	if len(items) != 1 || items["/closed/"].Status != "HTTP/1.1 403 Forbidden" {
		t.Fatal(rec.Body.String())
	}
}

func TestPropfindRecursionLimit(t *testing.T) {
	h, user, dir := newTestHandler(t)
	h.allowPropfindInfDepth = true

	cur := dir
	var hrefBuilder strings.Builder
	for i := 0; i < recursionMax; i++ {
		cur = filepath.Join(cur, "a")
		if err := os.Mkdir(cur, 0700); err != nil {
			t.Fatal(err)
		}
		hrefBuilder.WriteString("/a")
	}
	// File at level recursionMax-1 should still be listed as 200 OK.
	parentDir := filepath.Dir(cur)
	if err := os.WriteFile(filepath.Join(parentDir, "ok.txt"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	// File inside the level recursionMax directory must not be visited.
	if err := os.WriteFile(filepath.Join(cur, "too-deep.txt"), []byte("deep"), 0600); err != nil {
		t.Fatal(err)
	}

	limitHref := hrefBuilder.String() + "/"
	parentHref := strings.TrimSuffix(hrefBuilder.String(), "/a")
	okFileHref := parentHref + "/ok.txt"
	tooDeepFileHref := limitHref + "too-deep.txt"

	req := httptest.NewRequest("PROPFIND", "/", nil)
	req.Header.Set("Depth", "infinity")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 207 {
		t.Fatalf("status = %d, want 207", rec.Code)
	}
	items := parseResponses(t, rec.Body.String())
	if item, ok := items[okFileHref]; !ok || item.Status != "" {
		t.Fatalf("want 200 OK for %q, got %+v", okFileHref, item)
	}
	if item, ok := items[limitHref]; !ok || item.Status != "HTTP/1.1 500 Internal Server Error" {
		t.Fatalf("want 500 for %q, got %+v", limitHref, item)
	}
	if _, ok := items[tooDeepFileHref]; ok {
		t.Fatalf("unexpected child %q beyond recursion limit", tooDeepFileHref)
	}
}

func TestPropfindInvalidXMLNames(t *testing.T) {
	h, user, dir := newTestHandler(t)
	h.allowPropfindInfDepth = true

	if err := os.WriteFile(filepath.Join(dir, "good.txt"), []byte("good"), 0600); err != nil {
		t.Fatal(err)
	}
	badFile := "raw-\xff"
	if err := os.WriteFile(filepath.Join(dir, badFile), []byte("raw-bytes"), 0600); err != nil {
		t.Skipf("filesystem does not allow non-UTF-8 filenames: %v", err)
	}
	badDir := "baddir-\xff"
	if err := os.Mkdir(filepath.Join(dir, badDir), 0700); err != nil {
		t.Skipf("filesystem does not allow non-UTF-8 dirnames: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, badDir, "inner.txt"), []byte("inner-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	ctrlFile := "ctrl-\x01"
	if err := os.WriteFile(filepath.Join(dir, ctrlFile), []byte("ctrl-bytes"), 0600); err != nil {
		t.Skipf("filesystem does not allow control-char filenames: %v", err)
	}

	for _, depth := range []string{"1", "infinity"} {
		req := httptest.NewRequest("PROPFIND", "/", nil)
		req.Header.Set("Depth", depth)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, user)
		if rec.Code != 207 {
			t.Fatalf("depth %s: status = %d", depth, rec.Code)
		}
		body := rec.Body.String()
		if !utf8.ValidString(body) {
			t.Fatalf("depth %s: response is not valid UTF-8: %q", depth, body)
		}
		items := parseResponses(t, body)
		if item, ok := items["/good.txt"]; !ok || item.Status != "" {
			t.Fatalf("depth %s: good.txt = %+v", depth, item)
		}
		for _, want403 := range []string{"/raw-%FF", "/baddir-%FF/", "/ctrl-%01"} {
			if item, ok := items[want403]; !ok || item.Status != "HTTP/1.1 403 Forbidden" {
				t.Fatalf("depth %s: %q = %+v (body: %s)", depth, want403, item, body)
			}
		}
		if _, ok := items["/baddir-%FF/inner.txt"]; ok {
			t.Fatalf("depth %s: unexpectedly recursed into non-UTF-8 directory", depth)
		}
	}

	// Direct PROPFIND on invalid-XML paths also returns 403 in multistatus.
	for _, tc := range []struct {
		target, depth, wantHref string
	}{
		{"/raw-%FF", "0", "/raw-%FF"},
		{"/baddir-%FF/", "1", "/baddir-%FF/"},
		{"/baddir-%FF/inner.txt", "0", "/baddir-%FF/inner.txt"},
		{"/ctrl-%01", "0", "/ctrl-%01"},
	} {
		req := httptest.NewRequest("PROPFIND", tc.target, nil)
		req.Header.Set("Depth", tc.depth)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, user)
		if rec.Code != 207 {
			t.Fatalf("PROPFIND %s: status = %d", tc.target, rec.Code)
		}
		body := rec.Body.String()
		if !utf8.ValidString(body) {
			t.Fatalf("PROPFIND %s: invalid UTF-8 response", tc.target)
		}
		items := parseResponses(t, body)
		if len(items) != 1 || items[tc.wantHref].Status != "HTTP/1.1 403 Forbidden" {
			t.Fatalf("PROPFIND %s: items = %+v", tc.target, items)
		}
	}

	// Direct GET on non-UTF-8 / control-char paths remains allowed.
	for _, tc := range []struct {
		target, want string
	}{
		{"/raw-%FF", "raw-bytes"},
		{"/baddir-%FF/inner.txt", "inner-bytes"},
		{"/ctrl-%01", "ctrl-bytes"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", tc.target, nil), user)
		if rec.Code != 200 || rec.Body.String() != tc.want {
			t.Fatalf("GET %s: code=%d body=%q", tc.target, rec.Code, rec.Body.String())
		}
	}
}

func TestPropfindSymlinkDirectoryAndLoop(t *testing.T) {
	h, user, dir := newTestHandler(t)
	h.allowPropfindInfDepth = true

	if err := os.Mkdir(filepath.Join(dir, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "target", "file.txt"), []byte("hi"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	// Depth: infinity follows non-cyclic directory symlinks consistently with Depth: 1.
	req := httptest.NewRequest("PROPFIND", "/", nil)
	req.Header.Set("Depth", "infinity")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 207 {
		t.Fatalf("status = %d", rec.Code)
	}
	items := parseResponses(t, rec.Body.String())
	for _, wantOK := range []string{"/", "/target/", "/target/file.txt", "/link/", "/link/file.txt"} {
		if item, ok := items[wantOK]; !ok || item.Status != "" {
			t.Fatalf("want 200 OK for %q, got %+v", wantOK, item)
		}
	}

	// Dual self-referencing symlink loop must not explode and reports 508 on Depth: infinity.
	loopDir := filepath.Join(dir, "loop")
	if err := os.Mkdir(loopDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(loopDir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(loopDir, "b")); err != nil {
		t.Fatal(err)
	}

	req = httptest.NewRequest("PROPFIND", "/loop/", nil)
	req.Header.Set("Depth", "infinity")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 207 {
		t.Fatalf("loop infinity status = %d", rec.Code)
	}
	items = parseResponses(t, rec.Body.String())
	if len(items) != 3 {
		t.Fatalf("want 3 items for loop dir, got %+v", items)
	}
	if items["/loop/"].Status != "" {
		t.Fatalf("want 200 OK for /loop/, got %+v", items["/loop/"])
	}
	for _, want508 := range []string{"/loop/a/", "/loop/b/"} {
		if item, ok := items[want508]; !ok || item.Status != "HTTP/1.1 508 Loop Detected" {
			t.Fatalf("want 508 for %q, got %+v", want508, item)
		}
	}

	// Depth: 1 does not recurse into /loop/a or /loop/b, so both are 200 OK.
	req = httptest.NewRequest("PROPFIND", "/loop/", nil)
	req.Header.Set("Depth", "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 207 {
		t.Fatalf("loop depth 1 status = %d", rec.Code)
	}
	items = parseResponses(t, rec.Body.String())
	for _, wantOK := range []string{"/loop/", "/loop/a/", "/loop/b/"} {
		if item, ok := items[wantOK]; !ok || item.Status != "" {
			t.Fatalf("depth 1: want 200 OK for %q, got %+v", wantOK, item)
		}
	}
}

func TestPropfindAndCopyItemLimitAndLoop(t *testing.T) {
	h, user, dir := newTestHandler(t)
	h.allowPropfindInfDepth = true

	// Build a small non-cyclic diamond symlink DAG (8 levels -> >256 paths, no cycles).
	for i := 0; i <= 8; i++ {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("d%d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 8; i++ {
		target := filepath.Join("..", fmt.Sprintf("d%d", i+1))
		if err := os.Symlink(target, filepath.Join(dir, fmt.Sprintf("d%d", i), "a")); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		if err := os.Symlink(target, filepath.Join(dir, fmt.Sprintf("d%d", i), "b")); err != nil {
			t.Fatal(err)
		}
	}

	// Also create a flat directory with 60 files to verify Depth: 1 is not capped by maxRecursiveItems.
	flatDir := filepath.Join(dir, "flat")
	if err := os.Mkdir(flatDir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		if err := os.WriteFile(filepath.Join(flatDir, fmt.Sprintf("f%02d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	// And a symlink loop for COPY.
	loopDir := filepath.Join(dir, "loop")
	if err := os.Mkdir(loopDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(loopDir, "self")); err != nil {
		t.Fatal(err)
	}

	h.maxRecursiveItems = 50

	// PROPFIND Depth: infinity on DAG stops at maxRecursiveItems with a 500 item.
	req := httptest.NewRequest("PROPFIND", "/d0/", nil)
	req.Header.Set("Depth", "infinity")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 207 {
		t.Fatalf("PROPFIND DAG status = %d", rec.Code)
	}
	items := parseResponses(t, rec.Body.String())
	if len(items) != 51 {
		t.Fatalf("PROPFIND DAG items = %d, want 51 (50 OK + 1 500)", len(items))
	}
	errCount := 0
	for _, item := range items {
		if item.Status == "HTTP/1.1 500 Internal Server Error" {
			errCount++
		} else if item.Status != "" {
			t.Fatalf("unexpected item status: %+v", item)
		}
	}
	if errCount != 1 {
		t.Fatalf("want 1 500 item, got %d", errCount)
	}

	// PROPFIND Depth: 1 on flat directory is not capped by maxRecursiveItems.
	req = httptest.NewRequest("PROPFIND", "/flat/", nil)
	req.Header.Set("Depth", "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 207 {
		t.Fatalf("PROPFIND flat status = %d", rec.Code)
	}
	items = parseResponses(t, rec.Body.String())
	if len(items) != 61 {
		t.Fatalf("PROPFIND flat items = %d, want 61", len(items))
	}

	// COPY Depth: infinity on loop returns 508 Loop Detected.
	req = httptest.NewRequest("COPY", "/loop/", nil)
	req.Header.Set("Destination", "http://example.com/loop-copy/")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 508 {
		t.Fatalf("COPY loop status = %d, want 508", rec.Code)
	}

	// COPY Depth: infinity on DAG hits maxRecursiveItems and returns 500.
	req = httptest.NewRequest("COPY", "/d0/", nil)
	req.Header.Set("Destination", "http://example.com/dag-copy/")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != 500 {
		t.Fatalf("COPY DAG status = %d, want 500", rec.Code)
	}
}
