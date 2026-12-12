//go:build linux

package copyfilerange

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func openTestFile(t *testing.T, path string, data []byte) *os.File {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func requireFilePos(t *testing.T, name string, f *os.File, want int64) {
	t.Helper()
	pos, err := unix.Seek(int(f.Fd()), 0, unix.SEEK_CUR)
	if err != nil {
		t.Fatalf("%s seek: %v", name, err)
	}
	if pos != want {
		t.Fatalf("%s position = %d, want %d", name, pos, want)
	}
}

func TestCopyFileRangeFallbackOffsets(t *testing.T) {
	dir := t.TempDir()
	srcData := make([]byte, 300<<10)
	for i := range srcData {
		srcData[i] = byte(i)
	}
	const srcOff, dstOff = int64(1000), int64(5000)
	const length = 64 << 10

	src := openTestFile(t, filepath.Join(dir, "src"), srcData)
	dst := openTestFile(t, filepath.Join(dir, "dst"), []byte("prefix"))

	off1, off2 := srcOff, dstOff
	copied, err := copyFileRangeFallback(int(src.Fd()), &off1, int(dst.Fd()), &off2, length)
	if err != nil {
		t.Fatalf("copyFileRangeFallback: %v", err)
	}
	if copied != length {
		t.Fatalf("copied = %d, want %d", copied, length)
	}
	if off1 != srcOff+int64(copied) || off2 != dstOff+int64(copied) {
		t.Fatalf("offsets = (%d, %d), want (%d, %d)", off1, off2, srcOff+int64(copied), dstOff+int64(copied))
	}

	got := make([]byte, dstOff+int64(copied))
	if _, err := dst.ReadAt(got, 0); err != nil {
		t.Fatalf("read destination: %v", err)
	}
	wantPrefix := append([]byte("prefix"), make([]byte, dstOff-int64(len("prefix")))...)
	if !bytes.HasPrefix(got, wantPrefix) {
		t.Fatal("data before the destination offset was overwritten")
	}
	if !bytes.Equal(got[dstOff:], srcData[srcOff:srcOff+int64(copied)]) {
		t.Fatal("copied range differs from the source range")
	}

	// copy_file_range takes explicit offsets and must not move the
	// descriptor positions.
	requireFilePos(t, "source", src, 0)
	requireFilePos(t, "destination", dst, 0)
}

func TestCopyFileRangeFallbackEOF(t *testing.T) {
	dir := t.TempDir()
	srcData := bytes.Repeat([]byte{0x5a}, 1000)

	src := openTestFile(t, filepath.Join(dir, "src"), srcData)
	dst := openTestFile(t, filepath.Join(dir, "dst"), nil)

	off1, off2 := int64(900), int64(0)
	copied, err := copyFileRangeFallback(int(src.Fd()), &off1, int(dst.Fd()), &off2, 4096)
	if err != nil {
		t.Fatalf("copyFileRangeFallback: %v", err)
	}
	if copied != 100 {
		t.Fatalf("copied = %d, want 100", copied)
	}
	if off1 != 1000 || off2 != 100 {
		t.Fatalf("offsets = (%d, %d), want (1000, 100)", off1, off2)
	}

	got := make([]byte, 100)
	if _, err := dst.ReadAt(got, 0); err != nil {
		t.Fatalf("read destination: %v", err)
	}
	if !bytes.Equal(got, srcData[900:]) {
		t.Fatal("copied data differs from the source tail")
	}
}

func TestCopyFileRangeCopiesRange(t *testing.T) {
	dir := t.TempDir()
	srcData := make([]byte, 128<<10)
	for i := range srcData {
		srcData[i] = byte(i >> 3)
	}

	src := openTestFile(t, filepath.Join(dir, "src"), srcData)
	dst := openTestFile(t, filepath.Join(dir, "dst"), nil)

	off1, off2 := int64(1234), int64(77)
	dstStart := off2
	copied, err := CopyFileRange(int(src.Fd()), &off1, int(dst.Fd()), &off2, 32<<10, 0)
	if err != nil {
		t.Fatalf("CopyFileRange: %v", err)
	}
	if copied != 32<<10 {
		t.Fatalf("copied = %d, want %d", copied, 32<<10)
	}
	if off1 != 1234+int64(copied) || off2 != dstStart+int64(copied) {
		t.Fatalf("offsets = (%d, %d), want (%d, %d)", off1, off2, 1234+int64(copied), dstStart+int64(copied))
	}

	got := make([]byte, 32<<10)
	if _, err := dst.ReadAt(got, dstStart); err != nil {
		t.Fatalf("read destination: %v", err)
	}
	if !bytes.Equal(got, srcData[1234:1234+int64(copied)]) {
		t.Fatal("copied data differs from the source range")
	}
}

func TestCopyFileRangeNormalizesErrorCount(t *testing.T) {
	off1, off2 := int64(0), int64(0)
	n, err := CopyFileRange(-1, &off1, -1, &off2, 4096, 0)
	if err == nil {
		t.Fatal("copy with invalid descriptors returned no error")
	}
	if n != 0 {
		t.Fatalf("n = %d, want 0 on error", n)
	}
}
