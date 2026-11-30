//go:build unix

package wsfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHashDevIno(t *testing.T) {
	if got := hashDevIno(0, 0); got != 0 {
		t.Fatalf("zero identity = %#x, want 0", got)
	}
	if hashDevIno(1, 2) != hashDevIno(1, 2) {
		t.Fatal("hashDevIno is not deterministic")
	}
	if hashDevIno(1, 2) == hashDevIno(1, 3) {
		t.Fatal("different inodes on the same device collided")
	}
	if hashDevIno(1, 2) == hashDevIno(9, 2) {
		t.Fatal("the same inode on different devices collided")
	}
}

func TestFileIdentityFromStat(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fiA, err := os.Lstat(a)
	if err != nil {
		t.Fatal(err)
	}
	fiB, err := os.Lstat(b)
	if err != nil {
		t.Fatal(err)
	}

	if got := fileNLink(fiA); got != 1 {
		t.Fatalf("nlink = %d, want 1", got)
	}
	inoA := fileInoHash(fiA)
	inoB := fileInoHash(fiB)
	if inoA == 0 || inoB == 0 {
		t.Fatal("backend identity is missing")
	}
	if inoA == inoB {
		t.Fatal("different files got the same identity")
	}

	if err := os.Link(a, filepath.Join(dir, "a-link")); err != nil {
		t.Skipf("cannot create hard link: %v", err)
	}
	linkFi, err := os.Lstat(filepath.Join(dir, "a-link"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInoHash(linkFi); got != inoA {
		t.Fatalf("hard link identity = %#x, want %#x", got, inoA)
	}
	if got := fileNLink(linkFi); got != 2 {
		t.Fatalf("hard link count = %d, want 2", got)
	}
}
