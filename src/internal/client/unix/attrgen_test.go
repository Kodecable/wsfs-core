//go:build unix

package unix

import (
	"testing"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

// A Getattr reply may cross a local mutation: the reply is fetched before the
// file changes and arrives afterwards. Such a reply must not be stored, and a
// stored entry must not survive the mutation, because the kernel applies the
// size of a Getattr reply to i_size.
func TestAttrCacheGenerationGuard(t *testing.T) {
	n := &fsNode{}
	fi := wsfsprotocol.FileInfo{Size: 4096}

	n.attrGen.Store(1) // a mutation happened while a reply was in flight
	saveAttrCache(&n.attrCache, fi, 0, time.Minute)
	if _, ok := getAttrCache(&n.attrCache, n.attrGen.Load()); ok {
		t.Fatal("attribute cache served a stale generation")
	}

	saveAttrCache(&n.attrCache, fi, 1, time.Minute)
	if got, ok := getAttrCache(&n.attrCache, n.attrGen.Load()); !ok || got.Size != 4096 {
		t.Fatalf("current generation miss: ok=%v size=%d", ok, got.Size)
	}

	n.invalidateAttr()
	if _, ok := getAttrCache(&n.attrCache, n.attrGen.Load()); ok {
		t.Fatal("attribute cache survived invalidation")
	}
}
