package util

import (
	"os"
	"runtime"
	"testing"
	"testing/fstest"
)

func TestCTime(t *testing.T) {
	fi, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ct, ok := CTime(fi)
	switch runtime.GOOS {
	case "aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "linux", "netbsd", "openbsd", "solaris":
		if !ok || ct.IsZero() {
			t.Fatalf("missing status change time on %s", runtime.GOOS)
		}
	default:
		if ok {
			t.Fatalf("unexpected status change time on %s", runtime.GOOS)
		}
	}

	fi, err = (fstest.MapFS{"file": {}}).Stat("file")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := CTime(fi); ok {
		t.Fatal("unexpected status change time for virtual file")
	}
}
