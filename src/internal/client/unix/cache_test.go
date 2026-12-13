//go:build unix

package unix

import (
	"sync"
	"testing"
	"time"

	"wsfs-core/internal/client/session"
	"wsfs-core/internal/share/wsfsprotocol"

	fusefs "github.com/hanwen/go-fuse/v3/fs"
)

func TestAttrCacheGenerationGuard(t *testing.T) {
	n := &fsNode{}
	old, _ := n.attrCache.acquire(time.Minute)
	n.invalidateAttr()
	n.attrCache.publish(old, wsfsprotocol.FileInfo{})
	if n.attrCache.load() != nil {
		t.Fatal("attribute cache served a stale reply")
	}

	current, _ := n.attrCache.acquire(time.Minute)
	n.attrCache.publish(current, wsfsprotocol.FileInfo{Size: 4096})
	if got, hit := n.attrCache.acquire(time.Minute); !hit || got != current || got.value.Size != 4096 {
		t.Fatal("current attributes missing")
	}
	n.invalidateAttr()
	if n.attrCache.load() != nil {
		t.Fatal("attribute cache survived invalidation")
	}
}

// A READDIRPLUS reply captured before truncate must not restore the old
// size through a subsequent lookup, even if the parent cache started empty.
func TestLateDirectoryFillAfterTruncate(t *testing.T) {
	fs := &fileSystem{structTimeout: time.Minute}
	root := &fsNode{fsdata: fs}
	fusefs.NewNodeFS(root, &fusefs.Options{})
	child := &fsNode{fsdata: fs}
	inode := root.NewInode(t.Context(), child, fusefs.StableAttr{Ino: 2})
	root.AddChild("blob", inode, false)

	old, _ := root.dirCache.acquire(time.Minute)
	child.invalidateAttr()
	root.dirCache.publish(old, []session.DirItem{{Name: "blob"}})
	if root.dirCache.load() != nil {
		t.Fatal("stale listing survived child mutation")
	}
}

func TestCacheLastStartedWins(t *testing.T) {
	for _, newerFirst := range []bool{false, true} {
		var c cache[int]
		a, _ := c.acquire(time.Minute)
		b, hit := c.acquire(time.Minute)
		if hit || a == b || c.load() != nil {
			t.Fatal("pending fill was shared or visible")
		}
		if newerFirst {
			c.publish(b, 2)
			c.publish(a, 1)
		} else {
			c.publish(a, 1)
			if c.load() != nil {
				t.Fatal("superseded reply published while newer request pending")
			}
			c.publish(b, 2)
		}
		if s := c.load(); s != b || s.value != 2 {
			t.Fatal("latest registration did not win")
		}
	}
}

func TestCacheFailedFill(t *testing.T) {
	var c cache[int]
	old, _ := c.acquire(time.Minute)
	newer, _ := c.acquire(time.Minute)
	c.discard(newer)
	c.publish(old, 1)
	if c.ptr.Load() != nil {
		t.Fatal("failure restored an older request")
	}
	old, _ = c.acquire(time.Minute)
	newer, _ = c.acquire(time.Minute)
	c.discard(old)
	c.publish(newer, 2)
	if c.load() != newer {
		t.Fatal("old failure discarded a newer request")
	}
}

func TestCacheEmptyExpiredAndDisabled(t *testing.T) {
	var c cache[[]session.DirItem]
	if s, hit := c.acquire(0); s != nil || hit {
		t.Fatal("disabled cache registered a fill")
	}
	c.seed(nil, time.Now().Add(-time.Minute))
	if c.load() != nil {
		t.Fatal("expired directory is visible")
	}
	s, hit := c.acquire(time.Minute)
	if hit {
		t.Fatal("expired directory reused")
	}
	c.publish(s, nil)
	if got, hit := c.acquire(time.Minute); !hit || got != s || got.value != nil {
		t.Fatal("empty directory not cached")
	}
}

func TestCachedOpenPinsSnapshot(t *testing.T) {
	n := &fsNode{fsdata: &fileSystem{}}
	n.dataCache.seed([]byte("abcd"), time.Now().Add(time.Minute))
	f, _, err := n.Open(t.Context(), 0)
	if err != 0 {
		t.Fatal(err)
	}
	n.dataCache.invalidate()
	for off, want := range map[int64]string{1: "bc", 3: "d", 4: "", 5: ""} {
		buf := make([]byte, 2)
		r, err := n.Read(t.Context(), f, buf, off)
		if err != 0 {
			t.Fatal(err)
		}
		got, err := r.Bytes(buf)
		if err != 0 || string(got) != want {
			t.Fatalf("read at %d = %q, %v, want %q", off, got, err, want)
		}
		r.Done()
	}
}

func TestCacheConcurrentPublication(t *testing.T) {
	var c cache[wsfsprotocol.FileInfo]
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 1000 {
				s, hit := c.acquire(time.Minute)
				if !hit {
					c.publish(s, wsfsprotocol.FileInfo{Size: uint64(i), InoHash: ^uint64(i)})
				} else if s.value.Size != ^s.value.InoHash {
					t.Error("partially initialized attributes")
					return
				}
				if i%4 == 0 {
					c.invalidate()
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkAttrCache(b *testing.B) {
	var c cache[wsfsprotocol.FileInfo]
	b.Run("Fill", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			c.invalidate()
			s, _ := c.acquire(time.Minute)
			c.publish(s, wsfsprotocol.FileInfo{Size: 4096})
		}
	})
	b.Run("Hit", func(b *testing.B) {
		c.seed(wsfsprotocol.FileInfo{}, time.Now().Add(time.Hour))
		b.ReportAllocs()
		for b.Loop() {
			c.acquire(time.Minute)
		}
	})
}
