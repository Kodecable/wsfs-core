//go:build unix

package wsfs

import (
	"testing"
	"wsfs-core/internal/share/wsfsprotocol"
)

func TestUnixRangeChecks(t *testing.T) {
	s, conn := newConnectedTestSession(t)
	fd := openTestFile(t, s, conn)
	for _, tc := range []struct {
		name         string
		offset, size uint64
	}{
		{"allocate offset", overMaxInt64, 1},
		{"allocate size", 0, overMaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.cmdAllocate(2, wsfsprotocol.CmdAllocateStruct{FD: fd, Offset: tc.offset, Size: tc.size})
			if code, _ := readTestResponse(t, conn, 2); code != wsfsprotocol.ErrorInvalid {
				t.Fatalf("got code %d, want ErrorInvalid", code)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		src, dst uint64
	}{
		{"copy source offset", overMaxInt64, 0},
		{"copy destination offset", 0, overMaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.cmdCopyFileRange(3, wsfsprotocol.CmdCopyFileRangeStruct{SrcFD: fd, DstFD: fd, SrcOffset: tc.src, DstOffset: tc.dst, Size: 1})
			if code, _ := readTestResponse(t, conn, 3); code != wsfsprotocol.ErrorInvalid {
				t.Fatalf("got code %d, want ErrorInvalid", code)
			}
		})
	}
}
