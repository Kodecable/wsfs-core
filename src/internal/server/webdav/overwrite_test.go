package webdav

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveOverwrite(t *testing.T) {
	testOverwrite(t, "MOVE")
}

func TestCopyOverwrite(t *testing.T) {
	testOverwrite(t, "COPY")
}

func testOverwrite(t *testing.T, method string) {
	for _, tc := range []struct {
		name, overwrite string
		status          int
	}{
		{"default", "", http.StatusNoContent},
		{"allow", "T", http.StatusNoContent},
		{"deny", "F", http.StatusPreconditionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, user, dir := newTestHandler(t)
			source := filepath.Join(dir, "source")
			target := filepath.Join(dir, "target")
			if err := os.WriteFile(source, []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(method, "/source", nil)
			req.Header.Set("Destination", "/target")
			if tc.overwrite != "" {
				req.Header.Set("Overwrite", tc.overwrite)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req, user)
			if rec.Code != tc.status {
				t.Fatalf("got %d, want %d", rec.Code, tc.status)
			}
			want := "new"
			if tc.overwrite == "F" {
				want = "old"
			}
			if method == "COPY" || tc.overwrite == "F" {
				if data, err := os.ReadFile(source); err != nil || string(data) != "new" {
					t.Fatalf("source changed: %q, %v", data, err)
				}
			} else if _, err := os.Stat(source); !os.IsNotExist(err) {
				t.Fatalf("expected source to be gone, got %v", err)
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != want {
				t.Fatalf("target = %q, %v, want %q", data, err, want)
			}
		})
	}
}

func TestOpenDestinationExclusive(t *testing.T) {
	target := filepath.Join(t.TempDir(), "target")
	f, err := openDestination(target, 0600, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if f, err := openDestination(target, 0600, false); !os.IsExist(err) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("expected destination conflict, got %v", err)
	}
}

func TestCopyDirectoryConflict(t *testing.T) {
	h, user, dir := newTestHandler(t)
	for _, name := range []string{"folder", "folder copy"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	child := filepath.Join(dir, "folder copy", "keep")
	if err := os.WriteFile(child, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("COPY", "/folder", nil)
	req.Header.Set("Destination", "/folder%20copy")
	req.Header.Set("Overwrite", "F")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req, user)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("got %d, want 412", rec.Code)
	}
	if data, err := os.ReadFile(child); err != nil || string(data) != "old" {
		t.Fatalf("existing directory changed: %q, %v", data, err)
	}
}

func TestCopyDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(source, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", target); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if status, err := copyFiles(source, target, false, 0, 0); status != http.StatusPreconditionFailed {
		t.Fatalf("got %d, want 412: %v", status, err)
	}
	if link, err := os.Readlink(target); err != nil || link != "missing" {
		t.Fatalf("symlink changed: %q, %v", link, err)
	}
	if status, err := copyFiles(source, target, true, 0, 0); status != http.StatusNoContent || err != nil {
		t.Fatalf("got %d, want 204: %v", status, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("unexpected symlink target: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "new" {
		t.Fatalf("target = %q, %v", data, err)
	}
}

func TestPutIfNoneMatch(t *testing.T) {
	for _, method := range []string{"PUT", "partial PUT"} {
		t.Run(method, func(t *testing.T) {
			send, _ := conditionClient(t, false)
			put := func(body, condition string, want int) {
				t.Helper()
				var headers []string
				if method == "partial PUT" {
					headers = append(headers, "Content-Range", "bytes 0-2/*")
				}
				if condition != "" {
					headers = append(headers, "If-None-Match", condition)
				}
				send("PUT", "/target", body, want, headers...)
			}
			put("old", "*", 201)
			put("bad", "*", 412)
			if got := send("GET", "/target", "", 200).Body.String(); got != "old" {
				t.Fatalf("target changed to %q", got)
			}
			status := 201
			if method == "partial PUT" {
				status = 204
			}
			put("new", `"other"`, status)
			put("end", "", status)
			if got := send("GET", "/target", "", 200).Body.String(); got != "end" {
				t.Fatalf("target = %q", got)
			}
		})
	}
}

func TestConcurrentCreateOnly(t *testing.T) {
	h, user, dir := newTestHandler(t)
	const writers = 8
	results := make(chan int, writers)
	start := make(chan struct{})
	for range writers {
		go func() {
			req := httptest.NewRequest("PUT", "/target", strings.NewReader("complete"))
			req.Header.Set("If-None-Match", "*")
			rec := httptest.NewRecorder()
			<-start
			h.ServeHTTP(rec, req, user)
			results <- rec.Code
		}()
	}
	close(start)
	created := 0
	for range writers {
		switch status := <-results; status {
		case http.StatusCreated:
			created++
		case http.StatusPreconditionFailed:
		default:
			t.Errorf("unexpected PUT status %d", status)
		}
	}
	if created != 1 {
		t.Fatalf("got %d successful creates", created)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "target")); err != nil || string(data) != "complete" {
		t.Fatalf("target = %q, %v", data, err)
	}
}
