//go:build unix

package timeval

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

func timesOf(t *testing.T, path string) Times {
	t.Helper()
	_, times, err := Stat(path, true)
	if err != nil {
		t.Fatal(err)
	}
	return times
}

func TestSetPathTimesIndependently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := time.Unix(1_600_000_000, 0)
	if err := os.Chtimes(path, base, base); err != nil {
		t.Fatal(err)
	}
	before := timesOf(t, path)
	if before.MTime.Seconds != base.Unix() {
		t.Fatalf("setup mtime = %v, want %v", before.MTime, base)
	}

	atime := wsfsprotocol.Timespec{Seconds: base.Unix() + 100}
	if err := SetPathTimes(path, &atime, nil, true); err != nil {
		t.Fatal(err)
	}
	got := timesOf(t, path)
	if got.ATime.Seconds != atime.Seconds {
		t.Fatalf("atime = %v, want %v", got.ATime, atime)
	}
	if got.MTime.Seconds != base.Unix() {
		t.Fatalf("mtime changed to %v by an atime-only update", got.MTime)
	}

	mtime := wsfsprotocol.Timespec{Seconds: base.Unix() + 200}
	if err := SetPathTimes(path, nil, &mtime, true); err != nil {
		t.Fatal(err)
	}
	got = timesOf(t, path)
	if got.MTime.Seconds != mtime.Seconds {
		t.Fatalf("mtime = %v, want %v", got.MTime, mtime)
	}
	if got.ATime.Seconds != atime.Seconds {
		t.Fatalf("atime changed to %v by an mtime-only update", got.ATime)
	}
}

func TestSetFDTimesIndependently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	base := time.Unix(1_620_000_000, 0)
	if err := os.Chtimes(path, base, base); err != nil {
		t.Fatal(err)
	}
	atime := wsfsprotocol.Timespec{Seconds: base.Unix() + 100}
	if err := SetFDTimes(int(f.Fd()), &atime, nil); err != nil {
		t.Fatal(err)
	}
	got := timesOf(t, path)
	if got.ATime.Seconds != atime.Seconds || got.MTime.Seconds != base.Unix() {
		t.Fatalf("times after fd atime update = %v/%v, want %v/%v", got.ATime, got.MTime, atime, base)
	}

	mtime := wsfsprotocol.Timespec{Seconds: base.Unix() + 200}
	if err := SetFDTimes(int(f.Fd()), nil, &mtime); err != nil {
		t.Fatal(err)
	}
	got = timesOf(t, path)
	if got.ATime.Seconds != atime.Seconds || got.MTime.Seconds != mtime.Seconds {
		t.Fatalf("times after fd mtime update = %v/%v, want %v/%v", got.ATime, got.MTime, atime, mtime)
	}
}
