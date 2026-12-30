package webdav

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wsfs-core/internal/server/config"
)

func TestContentTypeProbeConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.toml")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("[Webdav]\n"+data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c := config.Default
	for i, tc := range []struct {
		data string
		want config.ContentTypeProbe
	}{
		{"", "safe"},
		{"ContentTypeProbe = 'disable'\nEnableContentTypeProbe = true", "all"},
		{"ContentTypeProbe = 'all'\nEnableContentTypeProbe = false", "disable"},
		{"ContentTypeProbe = 'all'", "all"},
		{"", "safe"},
	} {
		write(tc.data)
		var err error
		if i == 0 {
			err = config.Decode(&c, path)
		} else {
			c, err = config.ReDecode(&c)
		}
		if err != nil {
			t.Fatal(err)
		}
		h, err := NewHandler(c.Webdav, noopErrorHandler{})
		if err != nil || h.contentTypeProbe != tc.want {
			t.Fatalf("config %q: handler = %+v, err = %v, want %q", tc.data, h, err, tc.want)
		}
	}
	for _, data := range []string{
		`ContentTypeProbe = ""`,
		`ContentTypeProbe = "invalid"`,
		"ContentTypeProbe = ''\nEnableContentTypeProbe = true",
	} {
		write(data)
		reloaded, err := config.ReDecode(&c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewHandler(reloaded.Webdav, noopErrorHandler{}); err == nil {
			t.Errorf("accepted invalid config %q", data)
		}
	}
}

func TestContentTypeProbe(t *testing.T) {
	const png = "\x89PNG\r\n\x1a\n"
	const html = "<html>hello</html>"
	const plain = "text/plain; charset=utf-8"
	const binary = "application/octet-stream"
	_, user, dir := newTestHandler(t)
	for _, tc := range []struct {
		mode                   config.ContentTypeProbe
		name, data, want, prop string
	}{
		{"disable", "file.png", png, binary, binary},
		{"safe", "page.html", html, binary, binary},
		{"safe", "icon.svg", "<svg/>", binary, binary},
		{"safe", "file.png", html, "image/png", "image/png"},
		{"safe", "image.unknown_wsfs", png, "image/png", binary},
		{"safe", "page", html, binary, binary},
		{"safe", "notes", "hello", plain, binary},
		{"safe", "data", "\x00\x01", binary, binary},
		{"safe", "doc", "%PDF-1.7", "application/pdf", binary},
		{"safe", "audio", "ID3hello", "audio/mpeg", binary},
		{"safe", "video", "\x1a\x45\xdf\xa3", "video/webm", binary},
		{"all", "page", html, "text/html; charset=utf-8", binary},
		{"all", "page.html", html, "text/html; charset=utf-8", "text/html; charset=utf-8"},
	} {
		t.Run(string(tc.mode)+"/"+tc.name, func(t *testing.T) {
			h, err := NewHandler(config.Webdav{ContentTypeProbe: &tc.mode}, noopErrorHandler{})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, tc.name), []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			propReq := httptest.NewRequest("PROPFIND", "/"+tc.name, nil)
			propReq.Header.Set("Depth", "0")
			props := httptest.NewRecorder()
			h.ServeHTTP(props, propReq, user)
			if props.Code != http.StatusMultiStatus || !strings.Contains(props.Body.String(), "<D:getcontenttype>"+tc.prop+"</D:getcontenttype>") {
				t.Fatalf("PROPFIND: %d %s", props.Code, props.Body)
			}

			for _, method := range []string{"GET", "HEAD"} {
				req := httptest.NewRequest(method, "/"+tc.name, nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req, user)
				header := rec.Result().Header
				if rec.Code != http.StatusOK || header.Get("Content-Type") != tc.want {
					t.Fatalf("%s: %d %v, want %q", method, rec.Code, header, tc.want)
				}
				wantOptions := "nosniff"
				if tc.mode == "all" {
					wantOptions = ""
				}
				if got := header.Get("X-Content-Type-Options"); got != wantOptions {
					t.Fatalf("%s: X-Content-Type-Options = %q, want %q", method, got, wantOptions)
				}
				wantBody := tc.data
				if method == "HEAD" {
					wantBody = ""
				}
				if rec.Body.String() != wantBody {
					t.Fatalf("%s body = %q, want %q", method, rec.Body, wantBody)
				}
			}
		})
	}
}

func TestContentTypeProbeRange(t *testing.T) {
	h, user, dir := newTestHandler(t)
	if err := os.WriteFile(filepath.Join(dir, "doc"), []byte("%PDF-1.7"), 0600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/doc", nil)
	req.Header.Set("Range", "bytes=5-7")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != http.StatusPartialContent || rec.Result().Header.Get("Content-Type") != "application/pdf" || rec.Body.String() != "1.7" {
		t.Fatalf("range response: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
}

func TestSafeContentTypeAliases(t *testing.T) {
	for _, ctype := range []string{
		"audio/matroska", "audio/x-matroska",
		"video/matroska", "video/x-matroska",
		"video/matroska-3d", "video/x-matroska-3d",
		"video/vnd.avi", "audio/mp2", "audio/x-m4b",
		"audio/x-aiff", "audio/x-aifc", "text/x-log; charset=utf-8",
	} {
		if !isSafeContentType(ctype) {
			t.Errorf("safe mode rejected %q", ctype)
		}
	}
}
