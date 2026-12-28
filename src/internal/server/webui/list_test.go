package webui

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
)

type fakeDirEntry struct {
	name  string
	isDir bool
	mode  fs.FileMode
	info  fs.FileInfo
	err   error
}

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return e.isDir }
func (e fakeDirEntry) Type() fs.FileMode          { return e.mode }
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return e.info, e.err }

type fakeFileInfo struct {
	name  string
	size  int64
	mode  fs.FileMode
	mtime time.Time
	isDir bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return f.mtime }
func (f fakeFileInfo) IsDir() bool        { return f.isDir }
func (f fakeFileInfo) Sys() any           { return nil }

type scriptedDirReader struct {
	steps []struct {
		entries []os.DirEntry
		err     error
	}
	idx int
}

func (r *scriptedDirReader) ReadDir(int) ([]os.DirEntry, error) {
	if r.idx >= len(r.steps) {
		return nil, io.EOF
	}
	step := r.steps[r.idx]
	r.idx++
	return step.entries, step.err
}

func newTestHandler(t *testing.T) *Handler {
	t.Helper()
	h, err := NewHandler(config.Webui{}, "testcache")
	if err != nil {
		t.Fatalf("NewHandler failed: %v", err)
	}
	return h
}

func TestServeListStreamingAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "alpha.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "subdir"), filepath.Join(dir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "broken")); err != nil {
		t.Fatal(err)
	}

	h := newTestHandler(t)
	user := &storage.User{Storage: &storage.Storage{Path: dir}}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeList(rec, req, user)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="alpha.txt">alpha.txt</a>`,
		`title="5 Byte(s)"`,
		`class="dirItem"`,
		`href="subdir/">subdir/</a>`,
		`href="linkdir/">linkdir/</a>`,
		`href="broken">broken</a>`,
		`</tbody>`,
		`</html>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in response:\n%s", want, body)
		}
	}
	if strings.Contains(body, `class="empty"`) {
		t.Error("unexpected empty directory row in non-empty directory")
	}
}

func TestServeListEmptyAndHead(t *testing.T) {
	dir := t.TempDir()
	h := newTestHandler(t)
	user := &storage.User{Storage: &storage.Storage{Path: dir}}

	// Empty directory GET
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeList(rec, req, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `<tr class="empty"><td colspan="3" data-t>Empty directory</td></tr>`) {
		t.Errorf("missing empty directory hint")
	}

	// HEAD request returns 200 with no body
	headReq := httptest.NewRequest(http.MethodHead, "/", nil)
	headRec := httptest.NewRecorder()
	h.ServeList(headRec, headReq, user)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD expected 200, got %d", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD expected empty body, got %d bytes", headRec.Body.Len())
	}

	// Missing directory returns 404
	missReq := httptest.NewRequest(http.MethodGet, "/nope/", nil)
	missRec := httptest.NewRecorder()
	h.ServeList(missRec, missReq, user)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("missing dir expected 404, got %d", missRec.Code)
	}
}

func TestStreamListFallbackOnEntryInfoError(t *testing.T) {
	h := newTestHandler(t)
	user := &storage.User{Storage: &storage.Storage{Path: "/unused"}}

	goodTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reader := &scriptedDirReader{
		steps: []struct {
			entries []os.DirEntry
			err     error
		}{
			{
				entries: []os.DirEntry{
					fakeDirEntry{
						name: "broken-stat.bin",
						err:  errors.New("stat failed"),
					},
					fakeDirEntry{
						name: "good.txt",
						info: fakeFileInfo{name: "good.txt", size: 42, mtime: goodTime},
					},
				},
				err: io.EOF,
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.streamList(rec, req, user, "/unused/", reader, 2)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="broken-stat.bin">broken-stat.bin</a>`,
		`title="0 Byte(s)">0 B</td>`,
		`title="Thu, 01 Jan 1970 00:00:00 GMT"`,
		`href="good.txt">good.txt</a>`,
		`title="42 Byte(s)">42 B</td>`,
		`</html>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in response:\n%s", want, body)
		}
	}
}

func TestStreamListMidStreamReadDirErrorEndsCleanly(t *testing.T) {
	h := newTestHandler(t)
	user := &storage.User{Storage: &storage.Storage{Path: "/unused"}}

	goodTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reader := &scriptedDirReader{
		steps: []struct {
			entries []os.DirEntry
			err     error
		}{
			{
				entries: []os.DirEntry{
					fakeDirEntry{
						name: "first.txt",
						info: fakeFileInfo{name: "first.txt", size: 10, mtime: goodTime},
					},
				},
				err: nil,
			},
			{
				entries: []os.DirEntry{
					fakeDirEntry{
						name: "partial.txt",
						info: fakeFileInfo{name: "partial.txt", size: 20, mtime: goodTime},
					},
				},
				err: errors.New("io error"),
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.streamList(rec, req, user, "/unused/", reader, 1)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="first.txt">first.txt</a>`,
		`href="partial.txt">partial.txt</a>`,
		`</tbody>`,
		`</html>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in response:\n%s", want, body)
		}
	}
	if strings.Contains(body, `class="empty"`) {
		t.Error("unexpected empty directory hint after partial stream")
	}
}

func TestStreamListInitialReadDirErrorReturnsErrorPage(t *testing.T) {
	h := newTestHandler(t)
	user := &storage.User{Storage: &storage.Storage{Path: "/unused"}}

	reader := &scriptedDirReader{
		steps: []struct {
			entries []os.DirEntry
			err     error
		}{
			{
				entries: nil,
				err:     os.ErrPermission,
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.streamList(rec, req, user, "/unused/", reader, 64)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Forbidden") {
		t.Errorf("expected Forbidden error page, got:\n%s", rec.Body.String())
	}
}
