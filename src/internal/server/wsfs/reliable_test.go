package wsfs

import (
	"bytes"
	"encoding/binary"
	"testing"

	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
)

func decodeEntries(t *testing.T, data []byte) []uint32 {
	t.Helper()
	var seqs []uint32
	for len(data) > 0 {
		if len(data) < 6 {
			t.Fatalf("truncated entry header: %d bytes left", len(data))
		}
		seq := binary.LittleEndian.Uint32(data[:4])
		n := int(binary.LittleEndian.Uint16(data[4:]))
		data = data[6:]
		if n > len(data) {
			t.Fatalf("entry %d claims %d bytes, %d left", seq, n, len(data))
		}
		data = data[n:]
		seqs = append(seqs, seq)
	}
	return seqs
}

func TestReliableRingAppendReadAdvance(t *testing.T) {
	r := newReliableRing()
	for i := range 3 {
		notify, ok := r.append([]byte{byte(i), 0})
		if !ok {
			t.Fatalf("append %d failed", i)
		}
		// Appends coalesce: only the first one wakes the client.
		if want := i == 0; notify != want {
			t.Fatalf("append %d: notify=%v, want %v", i, notify, want)
		}
	}
	// A second append before the client reads must not notify again.
	if notify, _ := r.append([]byte{9, 0}); notify {
		t.Fatal("duplicate notification while the channel is dirty")
	}

	got := decodeEntries(t, r.read(1024))
	want := []uint32{0, 1, 2, 3}
	if len(got) != len(want) {
		t.Fatalf("read seqs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("read seqs = %v, want %v", got, want)
		}
	}

	if !r.advance(2) {
		t.Fatal("advance to 2 rejected")
	}
	got = decodeEntries(t, r.read(1024))
	if len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("after advance: %v", got)
	}

	if !r.advance(4) {
		t.Fatal("advance to next rejected")
	}
	if data := r.read(1024); len(data) != 0 {
		t.Fatalf("read after full advance = %d bytes", len(data))
	}
	if r.pending() {
		t.Fatal("ring reports pending entries after consuming all")
	}
}

func TestReliableRingAdvanceValidation(t *testing.T) {
	r := newReliableRing()
	r.append([]byte{0})
	r.append([]byte{0}) // next = 2, cursor = 0

	if r.advance(3) {
		t.Fatal("advance beyond next accepted")
	}
	if !r.advance(0) {
		t.Fatal("no-op advance rejected")
	}
	if !r.advance(1) {
		t.Fatal("forward advance rejected")
	}
	if r.advance(0) {
		t.Fatal("backward advance accepted")
	}
	if !r.advance(2) {
		t.Fatal("advance to next rejected")
	}
}

func TestReliableRingReadKeepsEntriesWhole(t *testing.T) {
	r := newReliableRing()
	r.append(make([]byte, 10))
	r.append(make([]byte, 10))
	// 6 bytes of header per entry: only one entry fits into 20 bytes.
	if got := decodeEntries(t, r.read(20)); len(got) != 1 {
		t.Fatalf("read with small budget returned %v", got)
	}
	if r.count() != 2 {
		t.Fatalf("read consumed entries: count=%d", r.count())
	}
}

func TestReliableRingWraparound(t *testing.T) {
	r := newReliableRing()
	r.next = ^uint32(0) - 1 // 0xFFFFFFFE
	r.cursor = r.next
	r.append([]byte{0}) // seq 0xFFFFFFFE
	r.append([]byte{0}) // seq 0xFFFFFFFF
	r.append([]byte{0}) // seq 0

	if !r.advance(0) {
		t.Fatal("advance across the wraparound rejected")
	}
	got := decodeEntries(t, r.read(1024))
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("after wrap advance: %v", got)
	}
	if !r.advance(1) {
		t.Fatal("advance to wrapped next rejected")
	}
	if r.advance(^uint32(0)) {
		t.Fatal("backward advance after wraparound accepted")
	}
}

func TestReliableRingOverflow(t *testing.T) {
	r := newReliableRing()
	for range reliableRingCapacity {
		if _, ok := r.append([]byte{0}); !ok {
			t.Fatal("append failed before capacity")
		}
	}
	if _, ok := r.append([]byte{0}); ok {
		t.Fatal("append past capacity succeeded")
	}
}

type captureWriter struct{ data []byte }

func (w *captureWriter) Write(p []byte) (int, error) {
	w.data = append(w.data, p...)
	return len(p), nil
}
func (w *captureWriter) Close() error { return nil }
func (w *captureWriter) WriteAndClose(p []byte) error {
	w.data = append(w.data, p...)
	return nil
}
func (w *captureWriter) WritePartsAndClose(parts ...[]byte) error {
	for _, p := range parts {
		w.data = append(w.data, p...)
	}
	return nil
}
func (w *captureWriter) Abort() {}

func encodeCommand(t *testing.T, write func(w websocket.MessageWriter, scratch *[]byte) error) []byte {
	t.Helper()
	w := &captureWriter{}
	var scratch []byte
	if err := write(w, &scratch); err != nil {
		t.Fatal(err)
	}
	return w.data
}

func decodeBodies(t *testing.T, data []byte) [][]byte {
	t.Helper()
	var out [][]byte
	for len(data) > 0 {
		if len(data) < 6 {
			t.Fatalf("truncated entry header: %d bytes left", len(data))
		}
		n := int(binary.LittleEndian.Uint16(data[4:]))
		data = data[6:]
		if n > len(data) {
			t.Fatalf("entry claims %d bytes, %d left", n, len(data))
		}
		out = append(out, data[:n])
		data = data[n:]
	}
	return out
}

func newCommandTestSession(t *testing.T) *session {
	t.Helper()
	s := &session{
		storage:     &storage.Storage{Path: t.TempDir()},
		fastBuffers: make(chan []byte, 1),
		reliable:    newReliableRing(),
	}
	s.fastBuffers <- make([]byte, wsfsprotocol.MaxCommandLength)
	return s
}

func TestReliableCommandSet(t *testing.T) {
	for _, cmd := range []uint8{
		wsfsprotocol.CmdGetFileLock,
		wsfsprotocol.CmdSetFileLock,
		wsfsprotocol.CmdSetFileLockWait,
		wsfsprotocol.CmdRename,
		wsfsprotocol.CmdSetXAttr,
	} {
		if !isReliableCommand(cmd) {
			t.Fatalf("command %d must deliver through the reliable channel", cmd)
		}
	}
	for _, cmd := range []uint8{
		wsfsprotocol.CmdOpen,
		wsfsprotocol.CmdClose,
		wsfsprotocol.CmdGetReliableResponse,
		wsfsprotocol.CmdAdvanceReliableCursor,
	} {
		if isReliableCommand(cmd) {
			t.Fatalf("command %d must answer directly", cmd)
		}
	}
}

// Both commands are reliable-response commands: the dispatch must append
// ErrorAccepted before running them and deliver the result through the
// channel.
func TestReliableDispatchAppendsAcceptedAndResult(t *testing.T) {
	tests := []struct {
		name string
		cmd  uint8
		body []byte
	}{
		{
			name: "rename",
			cmd:  wsfsprotocol.CmdRename,
			body: encodeCommand(t, (&wsfsprotocol.CmdRenameStruct{OldPath: "/missing", NewPath: "/other"}).WriteAsWSMsg),
		},
		{
			name: "setxattr",
			cmd:  wsfsprotocol.CmdSetXAttr,
			body: encodeCommand(t, (&wsfsprotocol.CmdSetXAttrStruct{Path: "/missing", Key: "user.test", Value: []byte("v")}).WriteAsWSMsg),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newCommandTestSession(t)
			const mark = 9
			s.doCommandCall(mark, tc.cmd, bytes.NewReader(tc.body))
			if err := s.reliableGroup.Wait(); err != nil {
				t.Fatal(err)
			}
			if err := s.cmdGroup.Wait(); err != nil {
				t.Fatal(err)
			}

			bodies := decodeBodies(t, s.reliable.read(1<<20))
			if len(bodies) != 2 {
				t.Fatalf("entries = %d, want accepted + result", len(bodies))
			}
			if bodies[0][0] != mark || bodies[0][1] != wsfsprotocol.ErrorAccepted {
				t.Fatalf("first entry = %v, want accepted for mark %d", bodies[0], mark)
			}
			if bodies[1][0] != mark {
				t.Fatalf("result mark = %d, want %d", bodies[1][0], mark)
			}
			if code := bodies[1][1]; code == wsfsprotocol.ErrorAccepted || code == wsfsprotocol.ErrorPartialResponse {
				t.Fatalf("result code = %d, want a final code", code)
			}
		})
	}
}
