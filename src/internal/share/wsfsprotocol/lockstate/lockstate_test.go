package lockstate

import (
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

const (
	read  = wsfsprotocol.FILELOCK_READLOCK
	write = wsfsprotocol.FILELOCK_WRITELOCK
	unlk  = wsfsprotocol.FILELOCK_UNLOCK
)

func TestApplyReplacesAndMerges(t *testing.T) {
	tr := New()
	tr.Apply(1, 100, read, 0, 10)
	tr.Apply(1, 100, read, 10, 20)
	if pid, ok := tr.Match(read, 0, 20); !ok || pid != 100 {
		t.Fatalf("merged range match = %d %v", pid, ok)
	}

	tr.Apply(1, 100, write, 5, 15)
	if pid, ok := tr.Match(read, 0, 5); !ok || pid != 100 {
		t.Fatalf("head read range lost: %d %v", pid, ok)
	}
	if pid, ok := tr.Match(write, 5, 15); !ok || pid != 100 {
		t.Fatalf("write range missing: %d %v", pid, ok)
	}
	if pid, ok := tr.Match(read, 15, 20); !ok || pid != 100 {
		t.Fatalf("tail read range lost: %d %v", pid, ok)
	}
}

func TestUnlockSplits(t *testing.T) {
	tr := New()
	tr.Apply(1, 1, write, 0, 20)
	tr.Apply(1, 1, unlk, 5, 10)
	if _, ok := tr.Match(write, 0, 20); ok {
		t.Fatal("unlocked range still matches")
	}
	if pid, ok := tr.Match(write, 0, 5); !ok || pid != 1 {
		t.Fatalf("head: %d %v", pid, ok)
	}
	if pid, ok := tr.Match(write, 10, 20); !ok || pid != 1 {
		t.Fatalf("tail: %d %v", pid, ok)
	}
	tr.Apply(1, 1, unlk, 0, 20)
	if !tr.Empty() {
		t.Fatalf("not empty after full unlock: %v", tr.Owners())
	}
}

func TestReleaseAndOwners(t *testing.T) {
	tr := New()
	tr.Apply(1, 1, read, 0, 10)
	tr.Apply(2, 2, read, 20, 30)
	if got := len(tr.Owners()); got != 2 {
		t.Fatalf("owners = %v", tr.Owners())
	}
	tr.Release(1)
	if _, ok := tr.Match(read, 0, 10); ok {
		t.Fatal("released owner still matches")
	}
	if got := tr.Owners(); len(got) != 1 || got[0] != 2 {
		t.Fatalf("owners after release = %v", got)
	}
}

func TestMatchIsUniqueOnly(t *testing.T) {
	tr := New()
	tr.Apply(1, 10, read, 0, 10)
	tr.Apply(2, 20, read, 0, 10)
	if _, ok := tr.Match(read, 0, 10); ok {
		t.Fatal("ambiguous match reported a pid")
	}
	if _, ok := tr.Match(write, 0, 10); ok {
		t.Fatal("type mismatch reported a pid")
	}
	if _, ok := tr.Match(read, 0, 11); ok {
		t.Fatal("range mismatch reported a pid")
	}
}

func TestHasOwner(t *testing.T) {
	tr := New()
	if tr.HasOwner(7) {
		t.Fatal("empty tracker has an owner")
	}
	tr.Apply(7, 70, read, 0, 10)
	if !tr.HasOwner(7) {
		t.Fatal("owner is missing")
	}
	if tr.HasOwner(8) {
		t.Fatal("unexpected owner")
	}
	tr.Apply(7, 70, unlk, 0, 10)
	if tr.HasOwner(7) {
		t.Fatal("owner survived a full unlock")
	}
}
