package webdav

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wsfs-core/internal/server/config"
)

func conditionClient(t *testing.T, weak bool) (func(string, string, string, int, ...string) *httptest.ResponseRecorder, string) {
	t.Helper()
	return webdavTestClient(t, config.Webdav{Enable: true, EmitETagWeakPrefix: weak})
}

func webdavTestClient(t *testing.T, c config.Webdav) (func(string, string, string, int, ...string) *httptest.ResponseRecorder, string) {
	t.Helper()
	_, user, dir := newTestHandler(t)
	h, err := NewHandler(c, noopErrorHandler{})
	if err != nil {
		t.Fatal(err)
	}
	return func(method, path, body string, status int, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == "PATCH" {
			req.Header.Set("Content-Type", sabredavPartialUpdateContentType)
			req.Header.Set("X-Update-Range", "append")
		}
		for i := 0; i < len(headers); i += 2 {
			req.Header.Add(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req, user)
		if rec.Code != status {
			t.Fatalf("%s %s %v: got %d, want %d", method, path, headers, rec.Code, status)
		}
		return rec
	}, dir
}

func TestFileETag(t *testing.T) {
	for _, prefix := range []string{"", "W/"} {
		send, _ := conditionClient(t, prefix != "")
		put := send("PUT", "/a", "abc", 201, "If-None-Match", "*")
		tag := put.Header().Get("ETag")
		if !strings.HasPrefix(tag, prefix+"\"") || !strings.HasSuffix(tag, "\"") {
			t.Fatalf("bad ETag %q", tag)
		}
		bare := strings.TrimPrefix(tag, "W/")
		other := "W/" + bare
		if prefix != "" {
			other = bare
		}
		for _, method := range []string{"GET", "HEAD"} {
			r := send(method, "/a", "", 200, "If-Match", other)
			if got := r.Header().Get("ETag"); got != tag {
				t.Fatalf("%s: %q != %q", method, got, tag)
			}
			send(method, "/a", "", 304, "If-None-Match", other)
			send(method, "/a", "", 304, "If-None-Match", `"none"`, "If-None-Match", other)
			send(method, "/a", "", 412, "If-Match", `"none"`)
			send(method, "/a", "", 304, "If-Modified-Since", r.Header().Get("Last-Modified"))
		}
		xml := send("PROPFIND", "/", "", 207, "Depth", "1").Body.String()
		if strings.Count(xml, "<D:getetag>") != 1 || !strings.Contains(xml, "<D:getetag>"+tag+"</D:getetag>") {
			t.Fatal(xml)
		}
		send("GET", "/a", "", 200, "Range", "bytes=0-1", "If-Range", "W/"+bare)
		want := 206
		if prefix != "" {
			want = 200
		}
		send("GET", "/a", "", want, "Range", "bytes=0-1", "If-Range", bare)
		send("PUT", "/a", "bad", 412, "If-None-Match", other)
		send("PATCH", "/a", "bad", 412, "If-Match", `"stale"`)
		patch := send("PATCH", "/a", "d", 200, "If-Match", `"a,b", `+other)
		updated := patch.Header().Get("ETag")
		if updated == "" || updated == tag {
			t.Fatalf("PATCH tag %q", updated)
		}
		send("PUT", "/a", "bad", 412, "If-Match", tag)
		partial := send("PUT", "/a", "e", 204, "Content-Range", "bytes 4-4/*", "If-Match", updated)
		r := send("GET", "/a", "", 200)
		if r.Body.String() != "abcde" || partial.Header().Get("ETag") != r.Header().Get("ETag") {
			t.Fatal("partial PUT data or ETag mismatch")
		}
	}
}

func TestWritePreconditions(t *testing.T) {
	send, dir := conditionClient(t, false)
	send("PUT", "/a", "bad", 412, "If-Match", "*")
	send("PUT", "/a", "bad", 400, "If-None-Match", "*", "If-None-Match", `"x"`)
	send("PUT", "/a", "bad", 412, "If", "(<urn:uuid:absent>)")
	if _, err := os.Stat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Fatal("created file on failure")
	}
	tag := send("PUT", "/a", "original", 201).Header().Get("ETag")
	stale := time.Unix(1, 0).UTC().Format(http.TimeFormat)
	send("PUT", "/a", "bad", 412, "If-Unmodified-Since", stale)
	send("PUT", "/a", "bad", 412, "Content-Range", "bytes 0-2/*", "If-Match", `"bad"`)
	send("DELETE", "/a", "", 412, "If-None-Match", "*")
	send("MKCOL", "/b", "", 412, "If-Match", "*")
	send("COPY", "/a", "", 412, "Destination", "/b", "If-None-Match", tag)
	send("COPY", "/a", "", 201, "Destination", "/b", "If-Match", tag)
	send("MOVE", "/a", "", 412, "Destination", "/b", "If-Match", `"bad"`)
	if body := send("GET", "/a", "", 200).Body.String(); body != "original" {
		t.Fatal(body)
	}
	send("PUT", "/a", "ok", 204, "If-Match", tag, "If-Unmodified-Since", stale)
	send("PUT", "/a", "replace", 204, "Overwrite", "F")
	send("DELETE", "/a", "", 204, "If-Match", "*")
}

func TestDAVIf(t *testing.T) {
	send, _ := conditionClient(t, true)
	tag := send("PUT", "/a", "abc", 201).Header().Get("ETag")
	other := send("PUT", "/b", "xxxxy", 201).Header().Get("ETag")
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"(<urn:uuid:gone> [" + tag + "])", 412},
		{"(Not <urn:valid%20token>)", 200},
		{"</%62> ([" + other + "])", 200},
		{"(Not <urn:uuid:gone> [" + tag + "])", 200},
		{"(Not [" + tag + "])", 412},
		{"([" + strings.TrimPrefix(tag, "W/") + "])", 200},
		{"<http://example.com/b> ([" + other + "])", 200},
		{"</b> ([" + tag + "]) ([" + other + "])", 200},
		{"</a> ([" + other + "]) </b> ([" + other + "])", 200},
		{"(Not <DAV:no-lock>) </b> ([" + other + "])", 400},
	} {
		send("GET", "/a", "", tc.want, "If", tc.value)
	}
	send("GET", "/a", "", 400, "If", "(Not <DAV:no-lock>)", "If", "(Not <DAV:no-lock>)")
	send("PUT", "/a", "bad", 400, "If-Match", `"a b"`)
	send("PUT", "/a", "bad", 400, "If-None-Match", `W/"a b"`)
	send("PUT", "/a", "bad", 412, "If-Match", tag, "If", "(<DAV:no-lock>)")
	send("PUT", "/a", "bad", 412, "If-Match", other, "If", "(Not <DAV:no-lock>)")
	send("PROPFIND", "/a", "", 412, "Depth", "0", "If", "(<DAV:no-lock>)")
	send("PROPPATCH", "/a", "", 412, "If", "(<DAV:no-lock>)")
	send("COPY", "/a", "", 412, "Destination", "/b", "If", "</b> (["+tag+"])")
	send("MOVE", "/a", "", 204, "Destination", "/b", "If", "</b> (["+other+"])")
}
