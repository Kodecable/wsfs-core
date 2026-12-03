//go:build unix

package timeval

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

func TestStatFDReportsUnlinkedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	fi, _, err := StatFD(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 5 {
		t.Fatalf("size = %d, want 5", fi.Size())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("FileInfo has no syscall.Stat_t")
	}
	if st.Nlink != 0 {
		t.Fatalf("nlink = %d, want 0", st.Nlink)
	}
}

func TestSetPathTimesNoFollow(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}

	targetTime := wsfsprotocol.Timespec{Seconds: 1_600_000_000}
	if err := SetPathTimes(target, &targetTime, &targetTime, true); err != nil {
		t.Fatal(err)
	}

	linkATime := wsfsprotocol.Timespec{Seconds: 1_900_000_000}
	linkMTime := wsfsprotocol.Timespec{Seconds: 1_950_000_000}
	if err := SetPathTimes(link, &linkATime, &linkMTime, false); err != nil {
		t.Fatal(err)
	}

	li, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if li.ModTime().Unix() != linkMTime.Seconds {
		t.Fatalf("link mtime = %d, want %d", li.ModTime().Unix(), linkMTime.Seconds)
	}
	ti, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if ti.ModTime().Unix() != targetTime.Seconds {
		t.Fatalf("target mtime = %d, want %d (followed the link)", ti.ModTime().Unix(), targetTime.Seconds)
	}
}
