package webdav

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
)

type noopErrorHandler struct{}

func (noopErrorHandler) ServeErrorPage(rsp http.ResponseWriter, _ *http.Request, status int, msg string) {
	rsp.WriteHeader(status)
	_, _ = rsp.Write([]byte(msg))
}
func (noopErrorHandler) ServeError(rsp http.ResponseWriter, _ *http.Request, err error) {
	rsp.WriteHeader(http.StatusInternalServerError)
	_, _ = rsp.Write([]byte(err.Error()))
}
func (noopErrorHandler) ServeErrorMessage(rsp http.ResponseWriter, _ *http.Request, status int, msg string) {
	rsp.WriteHeader(status)
	_, _ = rsp.Write([]byte(msg))
}

func newTestHandler(t *testing.T) (*Handler, *storage.User, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.NewStorage(&config.Storage{Id: "test", Path: dir})
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	h, err := NewHandler(config.Webdav{Enable: true}, noopErrorHandler{})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	u := &storage.User{Name: "alice", Storage: st}
	return h, u, dir
}

func TestParseContentRange(t *testing.T) {
	valid := []struct {
		in   string
		want int64
	}{
		{"bytes 0-0/*", 0},
		{"bytes 3-6/*", 3},
		{"BYTES 10-20/21", 10},
		{"bytes 100-100/101", 100},
	}
	for _, tc := range valid {
		off, err := parseContentRange(tc.in)
		if err != nil {
			t.Errorf("parseContentRange(%q) error = %v, want nil", tc.in, err)
			continue
		}
		if off.offset != tc.want || off.whence != io.SeekStart {
			t.Errorf("parseContentRange(%q) = %+v, want offset=%d SeekStart", tc.in, off, tc.want)
		}
	}

	invalid := []string{
		"",
		"bytes=0-3/*",
		"items 0-3/*",
		"bytes */10",
		"bytes 5-3/*",
		"bytes 0-10/10",
		"bytes 0-10/5",
		"bytes -1-3/*",
		"bytes +1-3/*",
		"bytes 0-3/",
		"bytes 0-3/10/20",
		"bytes 0-3/* extra",
		"bytes 0-/* ",
	}
	for _, in := range invalid {
		if _, err := parseContentRange(in); err == nil {
			t.Errorf("parseContentRange(%q) = nil, want error", in)
		}
	}
}

func TestParseUpdateRange(t *testing.T) {
	valid := []struct {
		in     string
		offset int64
		whence int
	}{
		{"append", 0, io.SeekEnd},
		{"APPEND", 0, io.SeekEnd},
		{"bytes=0-", 0, io.SeekStart},
		{"bytes=123-", 123, io.SeekStart},
		{"bytes=10-20", 10, io.SeekStart},
		{"BYTES=5-5", 5, io.SeekStart},
		{"bytes=-5", -5, io.SeekEnd},
	}
	for _, tc := range valid {
		off, err := parseUpdateRange(tc.in)
		if err != nil {
			t.Errorf("parseUpdateRange(%q) error = %v", tc.in, err)
			continue
		}
		if off.offset != tc.offset || off.whence != tc.whence {
			t.Errorf("parseUpdateRange(%q) = %+v, want {%d %d}", tc.in, off, tc.offset, tc.whence)
		}
	}

	if _, err := parseUpdateRange("bytes=10-5"); !errors.Is(err, errUnsatisfiedRange) {
		t.Errorf("parseUpdateRange(bytes=10-5) = %v, want errUnsatisfiedRange", err)
	}

	for _, in := range []string{"", "bytes 0-3/*", "xxbytes=0-", "bytes=0-zzz", "bytes=-5-10"} {
		if _, err := parseUpdateRange(in); !errors.Is(err, errMalformedRange) {
			t.Errorf("parseUpdateRange(%q) = %v, want errMalformedRange", in, err)
		}
	}
}

type failingReader struct {
	data []byte
	sent bool
}

func (f *failingReader) Read(p []byte) (int, error) {
	if !f.sent {
		f.sent = true
		n := copy(p, f.data)
		return n, nil
	}
	return 0, errors.New("simulated read failure")
}

func TestPartialPutModDavBehavior(t *testing.T) {
	h, u, dir := newTestHandler(t)

	// 1. Update existing file at offset 3 -> 204, preserves surrounding bytes.
	filePath := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(filePath, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/file.txt", strings.NewReader("ABCD"))
	req.Header.Set("Content-Range", "bytes 3-6/*")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("partial PUT existing status = %d, want 204", rec.Code)
	}
	got, _ := os.ReadFile(filePath)
	if string(got) != "012ABCD789" {
		t.Fatalf("file content = %q, want %q", string(got), "012ABCD789")
	}

	// 2. Body length different from range end-start+1 is allowed (no length check).
	req = httptest.NewRequest(http.MethodPut, "/file.txt", strings.NewReader("XYZ"))
	req.Header.Set("Content-Range", "bytes 1-1/*")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("partial PUT mismatched length status = %d, want 204", rec.Code)
	}
	got, _ = os.ReadFile(filePath)
	if string(got) != "0XYZBCD789" {
		t.Fatalf("file content = %q, want %q", string(got), "0XYZBCD789")
	}

	// 3. Target does not exist -> creates file with 201 and leading null bytes.
	req = httptest.NewRequest(http.MethodPut, "/created.bin", strings.NewReader("HI"))
	req.Header.Set("Content-Range", "bytes 3-4/*")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusCreated {
		t.Fatalf("partial PUT new file status = %d, want 201", rec.Code)
	}
	got, _ = os.ReadFile(filepath.Join(dir, "created.bin"))
	if !bytes.Equal(got, []byte{0, 0, 0, 'H', 'I'}) {
		t.Fatalf("created.bin = %v, want [0 0 0 'H' 'I']", got)
	}

	// 4. Write failure on newly created file returns 500 without removing the file.
	req = httptest.NewRequest(http.MethodPut, "/partial-fail.bin", &failingReader{data: []byte("abc")})
	req.Header.Set("Content-Range", "bytes 0-2/*")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("partial PUT failing body status = %d, want 500", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, "partial-fail.bin")); err != nil {
		t.Fatalf("partial-fail.bin should remain after write error, stat err = %v", err)
	}

	// 5. Missing parent directory -> 409 Conflict.
	req = httptest.NewRequest(http.MethodPut, "/no-such-dir/a.txt", strings.NewReader("x"))
	req.Header.Set("Content-Range", "bytes 0-0/*")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusConflict {
		t.Fatalf("partial PUT missing parent status = %d, want 409", rec.Code)
	}

	// 6. Existing directory target -> 405 Method Not Allowed.
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPut, "/sub", strings.NewReader("x"))
	req.Header.Set("Content-Range", "bytes 0-0/*")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("partial PUT dir status = %d, want 405", rec.Code)
	}

	// 7. Malformed or duplicate Content-Range -> 400 and does NOT touch existing file.
	for _, hdrs := range [][]string{{"bytes 5-2/*"}, {"bytes 0-1/*", "bytes 2-3/*"}} {
		req = httptest.NewRequest(http.MethodPut, "/file.txt", strings.NewReader("BAD"))
		for _, v := range hdrs {
			req.Header.Add("Content-Range", v)
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req, u)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid Content-Range %v status = %d, want 400", hdrs, rec.Code)
		}
	}
	got, _ = os.ReadFile(filePath)
	if string(got) != "0XYZBCD789" {
		t.Fatalf("file content mutated by invalid Content-Range: %q", string(got))
	}
}

func TestPatchSabreDAVBehavior(t *testing.T) {
	h, u, dir := newTestHandler(t)

	// 1. Missing target -> 404 Not Found.
	req := httptest.NewRequest(http.MethodPatch, "/missing.txt", strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "bytes=0-")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("PATCH missing status = %d, want 404", rec.Code)
	}

	// Create base file.
	filePath := filepath.Join(dir, "data.txt")
	if err := os.WriteFile(filePath, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. WebUI style bytes=N- (no end, no Content-Length enforcement).
	req = httptest.NewRequest(http.MethodPatch, "/data.txt", strings.NewReader("XYZ"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "bytes=2-")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH bytes=2- status = %d, want 200", rec.Code)
	}
	got, _ := os.ReadFile(filePath)
	if string(got) != "abXYZf" {
		t.Fatalf("data.txt = %q, want %q", string(got), "abXYZf")
	}

	// 3. append
	req = httptest.NewRequest(http.MethodPatch, "/data.txt", strings.NewReader("!"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "append")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH append status = %d, want 200", rec.Code)
	}
	got, _ = os.ReadFile(filePath)
	if string(got) != "abXYZf!" {
		t.Fatalf("data.txt = %q, want %q", string(got), "abXYZf!")
	}

	// 4. Negative offset larger than file size -> 416 and does NOT overwrite offset 0.
	req = httptest.NewRequest(http.MethodPatch, "/data.txt", strings.NewReader("BOOM"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "bytes=-100")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("PATCH bytes=-100 status = %d, want 416", rec.Code)
	}
	got, _ = os.ReadFile(filePath)
	if string(got) != "abXYZf!" {
		t.Fatalf("data.txt mutated after invalid negative seek: %q", string(got))
	}

	// 5. Negative offset within file size -> works from EOF.
	req = httptest.NewRequest(http.MethodPatch, "/data.txt", strings.NewReader("?"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "bytes=-1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH bytes=-1 status = %d, want 200", rec.Code)
	}
	got, _ = os.ReadFile(filePath)
	if string(got) != "abXYZf?" {
		t.Fatalf("data.txt = %q, want %q", string(got), "abXYZf?")
	}

	// 6. Malformed range -> 400; start > end -> 416; wrong content-type -> 415.
	req = httptest.NewRequest(http.MethodPatch, "/data.txt", strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "invalid")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH malformed range status = %d, want 400", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPatch, "/data.txt", strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/x-sabredav-partialupdate")
	req.Header.Set("X-Update-Range", "bytes=5-2")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req, u)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("PATCH start>end status = %d, want 416", rec.Code)
	}
}
