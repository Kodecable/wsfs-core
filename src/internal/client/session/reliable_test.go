package session

import (
	"encoding/binary"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

func encodeEntry(seq uint32, mark, code uint8, payload []byte) []byte {
	out := make([]byte, 0, 8+len(payload))
	out = binary.LittleEndian.AppendUint32(out, seq)
	out = binary.LittleEndian.AppendUint16(out, uint16(2+len(payload)))
	out = append(out, mark, code)
	out = append(out, payload...)
	return out
}

func TestApplyEntriesRoutesAndDeduplicates(t *testing.T) {
	s := &Session{relWaiters: make(map[uint8]*relWaiter)}
	w := &relWaiter{result: make(chan relResult, 1)}
	s.relWaiters[7] = w

	data := append(encodeEntry(10, 7, wsfsprotocol.ErrorAccepted, nil),
		encodeEntry(11, 7, wsfsprotocol.ErrorLockConflict, nil)...)

	if !s.applyEntries(data) {
		t.Fatal("applyEntries rejected a well formed stream")
	}
	select {
	case r := <-w.result:
		if r.code != wsfsprotocol.ErrorLockConflict {
			t.Fatalf("code = %d", r.code)
		}
	default:
		t.Fatal("no result was routed")
	}
	if s.localCursor != 12 {
		t.Fatalf("localCursor = %d, want 12", s.localCursor)
	}

	// A lost advance makes the server send the entries again.
	if !s.applyEntries(data) {
		t.Fatal("replayed stream rejected")
	}
	select {
	case r := <-w.result:
		t.Fatalf("duplicate entry delivered again: %+v", r)
	default:
	}
}

func TestApplyEntriesAssemblesPartialPayload(t *testing.T) {
	s := &Session{relWaiters: make(map[uint8]*relWaiter)}
	w := &relWaiter{result: make(chan relResult, 1)}
	s.relWaiters[3] = w

	data := append(encodeEntry(0, 3, wsfsprotocol.ErrorAccepted, nil),
		encodeEntry(1, 3, wsfsprotocol.ErrorPartialResponse, []byte("ab"))...)
	data = append(data, encodeEntry(2, 3, wsfsprotocol.ErrorOK, []byte("cd"))...)
	if !s.applyEntries(data) {
		t.Fatal("applyEntries rejected a partial stream")
	}
	r := <-w.result
	if r.code != wsfsprotocol.ErrorOK || string(r.payload) != "abcd" {
		t.Fatalf("result = %d %q", r.code, r.payload)
	}
}

func TestApplyEntriesWraparound(t *testing.T) {
	s := &Session{relWaiters: make(map[uint8]*relWaiter), localCursor: ^uint32(0) - 1}
	w := &relWaiter{result: make(chan relResult, 1)}
	s.relWaiters[1] = w

	data := append(encodeEntry(^uint32(0)-1, 1, wsfsprotocol.ErrorAccepted, nil),
		encodeEntry(^uint32(0), 1, wsfsprotocol.ErrorOK, nil)...)
	if !s.applyEntries(data) {
		t.Fatal("applyEntries rejected a wrapping stream")
	}
	if s.localCursor != 0 {
		t.Fatalf("localCursor = %d, want 0", s.localCursor)
	}
	if r := <-w.result; r.code != wsfsprotocol.ErrorOK {
		t.Fatalf("code = %d", r.code)
	}
}

func TestApplyEntriesIgnoresUnknownMark(t *testing.T) {
	s := &Session{relWaiters: make(map[uint8]*relWaiter)}
	if !s.applyEntries(encodeEntry(5, 9, wsfsprotocol.ErrorOK, nil)) {
		t.Fatal("applyEntries rejected an entry for an unknown mark")
	}
	if s.localCursor != 6 {
		t.Fatalf("localCursor = %d, want 6", s.localCursor)
	}
}
