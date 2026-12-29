package webdav

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMoveOverwrite(t *testing.T) {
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
			req := httptest.NewRequest("MOVE", "/source", nil)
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
