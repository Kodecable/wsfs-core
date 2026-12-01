package wsfs

import (
	"encoding/binary"
	"sync"

	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/rs/zerolog/log"
)

// reliableRing is the per-session reliable response channel. Entries are
// appended in completion order and are read by the client with
// CmdGetReliableResponse. The client acknowledges its position with
// CmdAdvanceReliableCursor; entries behind the cursor are discarded.
type reliableRing struct {
	mu      sync.Mutex
	entries []reliableEntry
	next    uint32
	cursor  uint32
	// dirty is set when an entry is appended and cleared when the entries are
	// handed to the client, so that a burst of appends produces one
	// notification instead of one per entry.
	dirty bool
}

type reliableEntry struct {
	seq  uint32
	body []byte
}

// reliableRingCapacity bounds the entries of one session. A client cannot have
// more than 255 requests in flight, so a session that overflows is not
// consuming its channel at all.
const reliableRingCapacity = 1024

func newReliableRing() *reliableRing {
	return &reliableRing{}
}

// seqBefore orders sequence numbers under the u32 wraparound of the protocol.
func seqBefore(a, b uint32) bool {
	return int32(a-b) < 0
}

// append stores one response body and reports whether the client should be
// notified. It fails when the session is not consuming the channel.
func (r *reliableRing) append(body []byte) (notify bool, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) >= reliableRingCapacity {
		return false, false
	}
	cp := make([]byte, len(body))
	copy(cp, body)
	r.entries = append(r.entries, reliableEntry{seq: r.next, body: cp})
	r.next++
	notify = !r.dirty
	r.dirty = true
	return notify, true
}

// read returns whole entries starting at the cursor, encoded as
// [seq u32][len u16][body], until maxBytes would be exceeded.
func (r *reliableRing) read(maxBytes int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dirty = false
	out := make([]byte, 0, 256)
	for _, e := range r.entries {
		if len(out)+6+len(e.body) > maxBytes {
			break
		}
		var header [6]byte
		binary.LittleEndian.PutUint32(header[:4], e.seq)
		binary.LittleEndian.PutUint16(header[4:], uint16(len(e.body)))
		out = append(out, header[:]...)
		out = append(out, e.body...)
	}
	return out
}

// advance moves the cursor to target. It reports false when target is not a
// valid position: before the cursor under serial arithmetic, or after next.
func (r *reliableRing) advance(target uint32) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if target == r.cursor {
		return true
	}
	if !seqBefore(r.cursor, target) {
		return false
	}
	if seqBefore(r.next, target) {
		return false
	}
	r.cursor = target
	drop := 0
	for drop < len(r.entries) && seqBefore(r.entries[drop].seq, target) {
		drop++
	}
	if drop > 0 {
		r.entries = append([]reliableEntry(nil), r.entries[drop:]...)
	}
	return true
}

// pending reports whether entries above the cursor are buffered.
func (r *reliableRing) pending() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cursor != r.next
}

func (r *reliableRing) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// appendReliable buffers one response body for the client and sends a
// notification when the client should read it. Buffering never blocks on the
// connection.
func (s *session) appendReliable(body []byte) bool {
	notify, ok := s.reliable.append(body)
	if !ok {
		log.Error().Str("Id", s.Id).Msg("Reliable response channel overflow")
		s.writeLock.Lock()
		conn := s.conn
		s.writeLock.Unlock()
		if conn != nil {
			_ = conn.CloseNow()
		}
		return false
	}
	if notify && s.reliable.pending() {
		s.write([]byte{0, wsfsprotocol.ErrorNotifyPush})
	}
	return true
}

// isReliableCommand reports whether cmd delivers its result through the
// reliable response channel.
// reliableAccepted records that a reliable command was received, before it is
// executed. A client that does not see this entry after draining the channel
// knows the request was never received.
func (s *session) reliableAccepted(clientMark uint8) {
	s.appendReliable([]byte{clientMark, wsfsprotocol.ErrorAccepted})
}

// reliableResult appends the final entry of a reliable command, splitting the
// payload into ErrorPartialResponse entries when it does not fit.
func (s *session) reliableResult(clientMark uint8, code uint8, payload []byte) {
	const maxPayload = wsfsprotocol.MaxMsgSize - 2 - 6 - 2
	for len(payload) > maxPayload {
		chunk := payload[:maxPayload]
		payload = payload[maxPayload:]
		body := make([]byte, 0, 2+len(chunk))
		body = append(body, clientMark, wsfsprotocol.ErrorPartialResponse)
		body = append(body, chunk...)
		s.appendReliable(body)
	}
	body := make([]byte, 0, 2+len(payload))
	body = append(body, clientMark, code)
	body = append(body, payload...)
	s.appendReliable(body)
}

// reliableError appends the final entry of a reliable command with a
// human-readable description.
func (s *session) reliableError(clientMark uint8, code uint8, desc string) {
	if len(desc) > wsfsprotocol.MaxErrorDescLength {
		desc = desc[:wsfsprotocol.MaxErrorDescLength]
	}
	body := make([]byte, 0, 2+len(desc))
	body = append(body, clientMark, code)
	body = append(body, desc...)
	s.appendReliable(body)
}

func (s *session) cmdGetReliableResponse(clientMark uint8, _ wsfsprotocol.CmdGetReliableResponseStruct) {
	data := s.reliable.read(wsfsprotocol.MaxResponseLength - 2)
	if len(data) == 0 {
		s.writeRspOK(clientMark)
		return
	}
	if s.beginRsp(clientMark, wsfsprotocol.ErrorOK) {
		err := wsfsprotocol.RspReliableResponse{Data: data}.WriteAsWSMsg(s.writer, &s.writeBuf)
		s.writeDone(err)
	}
}

func (s *session) cmdAdvanceReliableCursor(clientMark uint8, req wsfsprotocol.CmdAdvanceReliableCursorStruct) {
	if !s.reliable.advance(req.Target) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "invalid reliable cursor")
		return
	}
	s.writeRspOK(clientMark)
}
