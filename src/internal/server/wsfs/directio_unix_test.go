//go:build unix

package wsfs

import (
	"testing"
	"unsafe"

	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"
)

func TestDirectIOBuffers(t *testing.T) {
	s := newSession(nil, "", "", nil, util.FsIds{}, FeatureOptions{})
	for range 2 * sessionFastBuffer {
		b := s.acquireFastBuffer()
		if len(b) != wsfsprotocol.MaxCommandLength || cap(b) != len(b) || uintptr(unsafe.Pointer(&b[0]))%4096 != 0 {
			t.Fatal("invalid write buffer size or alignment")
		}
		s.releaseFastBuffer(b[:1])
		rsp := bufPool.Get().(*util.Buffer)
		rsp.Write([]byte{1, wsfsprotocol.ErrorOK})
		if len(rsp.Bytes) != MaxMsgSize || uintptr(unsafe.Pointer(&rsp.Bytes[rsp.Written()]))%4096 != 0 {
			t.Fatal("invalid read buffer size or payload alignment")
		}
		putBuf(rsp)
	}
}

func TestDirectReadLimit(t *testing.T) {
	h := fileHandle{}
	if h.readLimit() != maxReadPayLoad {
		t.Fatal("regular read limit changed")
	}
	h.direct = true
	if got := h.readLimit(); got != 28*1024 {
		t.Fatalf("direct read limit = %d", got)
	}
}
