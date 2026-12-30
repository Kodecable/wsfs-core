package webdav

import (
	"encoding/xml"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
