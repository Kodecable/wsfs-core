package wsfs

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

func TestOpenFlagExactMatchingAndUnknownRejection(t *testing.T) {
	s, conn := newConnectedTestSession(t)
	filePath := filepath.Join(s.storage.Path, "f")
	if err := os.WriteFile(filePath, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Unknown bit 0x8000 and stray high bit of O_SYNC (0x100000 without O_DSYNC) must be rejected.
	for _, badFlag := range []uint32{wsfsprotocol.O_RDONLY | 0x8000, wsfsprotocol.O_RDONLY | 0x100000} {
		s.cmdOpen(4, wsfsprotocol.CmdOpenStruct{Path: "/f", OFlag: badFlag, FMode: 0o644})
		code, _ := readTestResponse(t, conn, 4)
		if code != wsfsprotocol.ErrorInvalid {
			t.Fatalf("flag %#x: got code %d, want ErrorInvalid", badFlag, code)
		}
	}

	// O_DSYNC alone must open with O_DSYNC, not O_SYNC.
	s.cmdOpen(5, wsfsprotocol.CmdOpenStruct{Path: "/f", OFlag: wsfsprotocol.O_RDWR | wsfsprotocol.O_DSYNC, FMode: 0o644})
	code, payload := readTestResponse(t, conn, 5)
	if code != wsfsprotocol.ErrorOK {
		t.Fatalf("O_DSYNC open failed with code %d", code)
	}
	var rsp wsfsprotocol.RspOpen
	if err := wsfsprotocol.ReadRspOpenFromReader(&rsp, bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	fh, ok := s.loadFD(rsp.FD)
	if !ok {
		t.Fatal("missing opened fd")
	}
	defer s.cmdClose(6, wsfsprotocol.CmdCloseStruct{FD: rsp.FD})

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fh.fd), syscall.F_GETFL, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	if int(flags)&syscall.O_DSYNC == 0 {
		t.Fatalf("expected O_DSYNC on fd, got flags %#x", flags)
	}
	if int(flags)&syscall.O_SYNC == syscall.O_SYNC {
		t.Fatalf("O_DSYNC request unexpectedly set O_SYNC: flags %#x", flags)
	}
}
