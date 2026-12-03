package util

import (
	"path/filepath"
	"testing"
)

func TestRelPathUnderRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	outside := filepath.Join(t.TempDir(), "outside")
	tests := []struct {
		name   string
		target string
		want   string
		ok     bool
	}{
		{"under root", filepath.Join(root, "a", "b"), "/a/b", true},
		{"root itself", root, "/", true},
		{"outside root", filepath.Join(outside, "a"), "", false},
		{"shared prefix", root + "x", "", false},
		{"relative", "a/b", "a/b", true},
		{"relative trailing slash", "a/", "a/", true},
		{"empty", "", "", false},
		{"host root", string(filepath.Separator), "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RelPathUnderRoot(root, tc.target)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && got != tc.want {
				t.Fatalf("path = %q, want %q", got, tc.want)
			}
		})
	}
}
