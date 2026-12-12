package session

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/rs/zerolog/log"
)

// relResult is the outcome of one reliable request.
type relResult struct {
	code    uint8
	payload []byte
	err     error
}

// relWaiter is one reliable request that has been sent and is waiting for its
// entries.
type relWaiter struct {
	mark      uint8
	cmd       uint8
	write     func() error
	accepted  bool
	retried   bool
	sentEpoch uint32
	chunks    []byte
	result    chan relResult
}

// seqBefore orders entries under the u32 wraparound of the protocol.
func seqBefore(a, b uint32) bool {
	return int32(a-b) < 0
}

func (s *Session) pokeReliable() {
	select {
	case s.reliableWake <- struct{}{}:
	default:
	}
}

// runReliable is the only consumer of the reliable response channel. Every
// trigger (server notification, periodic fallback, reconnect) lands in
// reliableWake and is served here, one drain at a time.
func (s *Session) runReliable() {
	for {
		select {
		case <-s.reliableWake:
		case <-s.done:
			return
		}
		s.drainReliable()
	}
}

// runReliableTicker breaks a stale channel when the filesystem was active but
// no notification arrived: some entries could have been buffered without the
// wakeup reaching us. The interval carries jitter so that many mounts do not
// poll in lockstep.
func (s *Session) runReliableTicker() {
	for {
		delay := 60*time.Second + time.Duration(rand.Int63n(int64(30*time.Second)))
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-s.done:
			timer.Stop()
			return
		}
		requests := s.requestsSinceTick.Swap(0)
		notified := s.notifiedSinceTick.Swap(false)
		if requests > 0 && !notified {
			log.Debug().Uint32("Requests", requests).Msg("Reliable response fallback poll")
			s.pokeReliable()
		}
	}
}

// drainReliable reads the buffered entries, applies them and advances the
// cursor. It stops at the first error; the next wakeup retries.
func (s *Session) drainReliable() {
	epoch := s.drainEpoch.Add(1)
	for {
		data, err := s.getReliable()
		if err != nil {
			return
		}
		if len(data) == 0 {
			break
		}
		if !s.applyEntries(data) {
			return
		}
		if err := s.advanceReliable(s.localCursor); err != nil {
			return
		}
	}
	s.retryNotSent(epoch)
}

func (s *Session) getReliable() ([]byte, error) {
	mark, ok := s.internalMark()
	if !ok {
		return nil, ErrConnectionLost
	}
	connDone, ok := s.beginRequest(mark, wsfsprotocol.CmdGetReliableResponse)
	if !ok {
		s.releaseClientMark(mark)
		return nil, ErrConnectionLost
	}
	err := wsfsprotocol.CmdGetReliableResponseStruct{}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(mark)
		return nil, ErrConnectionLost
	}
	rsp, err := s.waitResponse(mark, connDone)
	if err != nil {
		s.releaseClientMark(mark)
		return nil, err
	}
	defer bufPool.Put(rsp)
	if rsp.Bytes[1] != wsfsprotocol.ErrorOK {
		s.releaseClientMark(mark)
		log.Warn().Uint8("Code", rsp.Bytes[1]).Msg("Reliable response read failed")
		return nil, ErrConnectionLost
	}
	var out wsfsprotocol.RspReliableResponse
	if err := wsfsprotocol.ReadRspReliableResponseFromReader(&out, bytes.NewReader(rsp.Bytes[2:rsp.Written()])); err != nil {
		s.releaseClientMark(mark)
		log.Error().Err(err).Msg("Failed to decode reliable response")
		return nil, ErrConnectionLost
	}
	s.releaseClientMark(mark)
	// The decoder may alias the pooled buffer, so hand out a copy.
	return append([]byte(nil), out.Data...), nil
}

func (s *Session) advanceReliable(target uint32) error {
	mark, ok := s.internalMark()
	if !ok {
		return ErrConnectionLost
	}
	connDone, ok := s.beginRequest(mark, wsfsprotocol.CmdAdvanceReliableCursor)
	if !ok {
		s.releaseClientMark(mark)
		return ErrConnectionLost
	}
	err := wsfsprotocol.CmdAdvanceReliableCursorStruct{Target: target}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(mark)
		return ErrConnectionLost
	}
	rsp, err := s.waitResponse(mark, connDone)
	if err != nil {
		s.releaseClientMark(mark)
		return err
	}
	code := rsp.Bytes[1]
	bufPool.Put(rsp)
	s.releaseClientMark(mark)
	if code != wsfsprotocol.ErrorOK {
		log.Warn().Uint8("Code", code).Uint32("Target", target).Msg("Reliable cursor advance rejected")
		return ErrConnectionLost
	}
	return nil
}

// internalMark allocates a mark for a channel command. When the pool is
// exhausted the command is retried once after five seconds; a second failure
// gives up until the periodic fallback tries again.
func (s *Session) internalMark() (uint8, bool) {
	if mark, ok := s.newClientMark(); ok {
		return mark, true
	}
	log.Warn().Msg("No client mark available for the reliable response channel")
	select {
	case <-time.After(5 * time.Second):
	case <-s.done:
		return 0, false
	}
	if mark, ok := s.newClientMark(); ok {
		return mark, true
	}
	log.Warn().Msg("Still no client mark for the reliable response channel")
	return 0, false
}

// applyEntries routes decoded entries to their waiters and advances the local
// cursor. It reports false when the stream is malformed.
func (s *Session) applyEntries(data []byte) bool {
	for len(data) > 0 {
		if len(data) < 6 {
			log.Error().Msg("Truncated reliable entry header")
			return false
		}
		seq := binary.LittleEndian.Uint32(data[:4])
		size := int(binary.LittleEndian.Uint16(data[4:]))
		if 6+size > len(data) {
			log.Error().Msg("Truncated reliable entry body")
			return false
		}
		body := data[6 : 6+size]
		data = data[6+size:]
		if seqBefore(seq, s.localCursor) {
			// Delivered before; the advance was lost.
			continue
		}
		s.localCursor = seq + 1
		if len(body) < 2 {
			log.Error().Msg("Malformed reliable entry")
			return false
		}
		mark, code := body[0], body[1]
		payload := body[2:]

		s.relMu.Lock()
		w := s.relWaiters[mark]
		s.relMu.Unlock()
		if w == nil {
			continue
		}
		switch code {
		case wsfsprotocol.ErrorAccepted:
			s.relMu.Lock()
			w.accepted = true
			w.retried = false
			s.relMu.Unlock()
		case wsfsprotocol.ErrorPartialResponse:
			w.chunks = append(w.chunks, payload...)
		default:
			chunks := append(w.chunks, payload...)
			w.chunks = nil
			select {
			case w.result <- relResult{code: code, payload: chunks}:
			default:
			}
		}
	}
	return true
}

// failReliable reports a closed session to every waiting reliable request.
func (s *Session) failReliable(err error) {
	s.relMu.Lock()
	defer s.relMu.Unlock()
	for _, w := range s.relWaiters {
		select {
		case w.result <- relResult{err: err}:
		default:
		}
	}
}

// retryNotSent tells every reliable request that the server provably did not
// receive it: its acceptance entry is absent from a fully drained channel.
func (s *Session) retryNotSent(epoch uint32) {
	s.relMu.Lock()
	defer s.relMu.Unlock()
	for _, w := range s.relWaiters {
		if w.accepted || w.retried {
			continue
		}
		// Only requests that were on the wire before this drain started can
		// be proven unsent: a later acceptance entry may not have been
		// appended yet.
		if w.sentEpoch >= epoch {
			continue
		}
		w.retried = true
		select {
		case w.result <- relResult{err: ErrRequestNotSent}:
		default:
		}
	}
}

// sendReliable writes one reliable request frame. It reports false when the
// connection is gone.
func (s *Session) sendReliable(w *relWaiter) bool {
	if _, ok := s.beginUserRequest(w.mark, w.cmd); !ok {
		return false
	}
	err := w.write()
	s.writeDone(err)
	if err != nil {
		return false
	}
	s.relMu.Lock()
	w.sentEpoch = s.drainEpoch.Load()
	s.relMu.Unlock()
	return true
}

// reliableCmd sends one request through the reliable channel and waits for its
// final entry. write serializes the request into the session writer; it is
// called again when the request provably never reached the server.
func (s *Session) reliableCmd(cmd uint8, write func() error) (payload []byte, code uint8) {
	w := &relWaiter{
		cmd:       cmd,
		write:     write,
		sentEpoch: s.drainEpoch.Load() + 1,
		result:    make(chan relResult, 1),
	}

	mark, ok := s.newClientMark()
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}
	w.mark = mark
	s.relMu.Lock()
	s.relWaiters[mark] = w
	s.relMu.Unlock()
	defer func() {
		s.relMu.Lock()
		delete(s.relWaiters, mark)
		s.relMu.Unlock()
		s.releaseClientMark(mark)
	}()

	for {
		if !s.sendReliable(w) {
			return nil, wsfsprotocol.ErrorIO
		}
		r := <-w.result
		if r.err == ErrRequestNotSent {
			s.relMu.Lock()
			w.retried = false
			s.relMu.Unlock()
			continue
		}
		if r.err != nil {
			return nil, wsfsprotocol.ErrorIO
		}
		return r.payload, r.code
	}
}

// fileLockCmd sends one lock command through the reliable channel and waits
// for its final entry.
func (s *Session) fileLockCmd(cmd uint8, fd uint32, lock wsfsprotocol.FileLockInfo) (out wsfsprotocol.FileLockInfo, code uint8) {
	payload, code := s.reliableCmd(cmd, func() error {
		switch cmd {
		case wsfsprotocol.CmdGetFileLock:
			return wsfsprotocol.CmdGetFileLockStruct{FD: fd, FileLock: lock}.WriteAsWSMsg(s.writer, &s.writeBuf)
		case wsfsprotocol.CmdSetFileLock:
			return wsfsprotocol.CmdSetFileLockStruct{FD: fd, FileLock: lock}.WriteAsWSMsg(s.writer, &s.writeBuf)
		case wsfsprotocol.CmdSetFileLockWait:
			return wsfsprotocol.CmdSetFileLockWaitStruct{FD: fd, FileLock: lock}.WriteAsWSMsg(s.writer, &s.writeBuf)
		}
		log.Error().Uint8("Command", cmd).Msg("Unknown reliable command")
		return ErrConnectionLost
	})
	if cmd != wsfsprotocol.CmdGetFileLock || code != wsfsprotocol.ErrorOK || len(payload) == 0 {
		return out, code
	}
	if err := wsfsprotocol.ReadFileLockInfoFromReader(&out, bytes.NewReader(payload)); err != nil {
		return wsfsprotocol.FileLockInfo{}, wsfsprotocol.ErrorIO
	}
	return out, code
}
