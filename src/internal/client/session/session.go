package session

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
	"github.com/rs/zerolog/log"
)

type ReDialFunc func() (*websocket.Conn, error)

const (
	maxFrameSize = wsfsprotocol.MaxMsgSize
	pingTimeout  = 10 * time.Second
)

type sessionState uint8

const (
	sessionStateRunning sessionState = iota
	sessionStateRecovering
	sessionStateClosing
	sessionStateClosed
)

var (
	// ErrConnectionLost is reported to a command whose response will never
	// arrive because the connection is gone. Each command maps it to its own
	// error code.
	ErrConnectionLost = errors.New("wsfs: connection lost")
	// ErrRequestNotSent is reported to a reliable request that the server
	// provably never received. The command may send it again.
	ErrRequestNotSent = errors.New("wsfs: request not sent")

	bufPool = sync.Pool{
		New: func() any {
			return util.NewBuffer(maxFrameSize)
		},
	}
	directReadSlotPool = sync.Pool{
		New: func() any {
			return &directReadSlot{done: make(chan struct{}, 1)}
		},
	}
)

type Session struct {
	directFDs sync.Map // uint32 -> struct{}, retained across session resumes

	exitErr error
	exitWg  sync.WaitGroup
	reDial  ReDialFunc

	pingInterval       time.Duration
	allowedXAttrPrefix []string
	autoXAttrAppend    bool
	exitOnce           sync.Once

	lifecycleLock sync.Mutex
	lifecycleCond *sync.Cond
	state         sessionState
	activeReqs    int

	conn      *websocket.Conn
	connDone  chan struct{}
	writer    websocket.MessageWriter
	writeBuf  []byte
	writeLock sync.Mutex

	connCtx       context.Context
	connCtxCancel context.CancelFunc
	connErr       error
	connErrLock   sync.Mutex

	// A mark remains locked from request creation until its final response has
	// been handed to its owner. Normal requests use the fixed responses channel
	// for that mark, so their caller consumes the final buffer and releases the
	// mark. ErrorPartialResponse is not final and leaves the mark locked.
	//
	// Direct reads need neither a response buffer nor the mark after their final
	// wire response. Their caller owns a request-private slot; the read loop
	// removes it, releases the mark, and signals the slot. A later request may
	// therefore reuse the mark without changing the old caller's result.
	//
	// The atomic pointers publish a slot from the request goroutine to the read
	// loop while writeLock is held, after beginUserRequest confirms s.conn is
	// active. Because stopConn clears s.conn under writeLock before running
	// failPending, only the read loop and its stopConn defer ever remove the
	// slot, and those paths are serialized. The caller returns the detached slot
	// to directReadSlotPool only after receiving its signal.
	responses       [256]chan *util.Buffer
	directReadSlots [256]atomic.Pointer[directReadSlot]
	lastMark        atomic.Uint32
	marks           [256]sync.Mutex

	// Reliable response channel state. relMu guards relWaiters and their state.
	relMu        sync.Mutex
	relWaiters   map[uint8]*relWaiter
	reliableWake chan struct{}
	done         chan struct{}

	requestsSinceTick atomic.Uint32
	drainEpoch        atomic.Uint32
	notifiedSinceTick atomic.Bool
	localCursor       uint32
}

type directReadSlot struct {
	dest []byte
	n    int
	code uint8
	err  error
	done chan struct{}
}

func NewSession(reDial ReDialFunc, pingInterval time.Duration, allowedXAttrPrefix []string, autoXAttrAppend bool) (*Session, error) {
	s := &Session{
		reDial:             reDial,
		pingInterval:       pingInterval,
		allowedXAttrPrefix: normalizeXAttrPrefixes(allowedXAttrPrefix),
		autoXAttrAppend:    autoXAttrAppend,
		state:              sessionStateRunning,
	}
	s.lifecycleCond = sync.NewCond(&s.lifecycleLock)
	s.relWaiters = make(map[uint8]*relWaiter)
	s.reliableWake = make(chan struct{}, 1)
	s.done = make(chan struct{})
	for i := range s.responses {
		s.responses[i] = make(chan *util.Buffer, 1)
	}
	go s.runReliable()
	go s.runReliableTicker()
	return s, nil
}

func normalizeXAttrPrefixes(prefixes []string) []string {
	filtered := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		if prefix == "" {
			log.Warn().Msg("Ignoring empty xattr prefix")
			continue
		}
		filtered = append(filtered, prefix)
	}
	return filtered
}

func (s *Session) exit(err error) {
	s.exitOnce.Do(func() {
		close(s.done)
		s.failReliable(ErrConnectionLost)
		s.lifecycleLock.Lock()
		s.exitErr = err
		s.state = sessionStateClosed
		s.lifecycleCond.Broadcast()
		s.lifecycleLock.Unlock()
		s.exitWg.Done()
	})
}

func (s *Session) newClientMark() (uint8, bool) {
	s.lifecycleLock.Lock()
	if s.state == sessionStateClosing || s.state == sessionStateClosed {
		s.lifecycleLock.Unlock()
		return 0, false
	}
	s.activeReqs += 1
	s.lifecycleLock.Unlock()

	var v uint8
	for {
		v = uint8(s.lastMark.Add(1))
		if s.marks[v].TryLock() {
			break
		}
	}
	return v, true
}

func (s *Session) releaseClientMark(clientMark uint8) {
	s.marks[clientMark].Unlock()

	s.lifecycleLock.Lock()
	s.activeReqs -= 1
	s.lifecycleCond.Broadcast()
	s.lifecycleLock.Unlock()
}

func (s *Session) Start(conn *websocket.Conn) {
	s.exitErr = nil
	s.exitWg.Add(1)
	s.lifecycleLock.Lock()
	s.state = sessionStateRunning
	s.lifecycleCond.Broadcast()
	s.lifecycleLock.Unlock()
	s.takeConn(conn)
}

func (s *Session) Wait() error {
	s.exitWg.Wait()
	return s.exitErr
}

func (s *Session) takeConn(conn *websocket.Conn) {
	conn.SetReadLimit(int64(maxFrameSize))
	connDone := make(chan struct{})
	connCtx, connCtxCancel := context.WithCancel(context.Background())
	s.writeLock.Lock()
	s.conn = conn
	s.connDone = connDone
	s.connCtx = connCtx
	s.connCtxCancel = connCtxCancel
	s.writeLock.Unlock()
	go s.readLoop(conn, connDone)
	if s.pingInterval > 0 {
		go s.pingLoop(conn, connCtx, connCtxCancel)
	}
}

func (s *Session) pingLoop(conn *websocket.Conn, ctx context.Context, connCancel context.CancelFunc) {
	ticker := time.NewTicker(s.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := conn.Ping(pingCtx)
		cancel()
		if err == nil {
			continue
		}

		if s.connErrLock.TryLock() {
			s.connErr = err
		}
		_ = conn.CloseNow()
		connCancel()
		return
	}
}

func (s *Session) Close() error {
	s.lifecycleLock.Lock()
	for {
		switch s.state {
		case sessionStateClosed, sessionStateClosing:
			s.lifecycleLock.Unlock()
			return s.Wait()
		case sessionStateRecovering:
			s.lifecycleCond.Wait()
		case sessionStateRunning:
			if s.activeReqs != 0 {
				s.lifecycleCond.Wait()
				continue
			}
			s.state = sessionStateClosing
			s.lifecycleCond.Broadcast()
			conn := s.conn
			s.lifecycleLock.Unlock()

			if conn == nil {
				s.exit(nil)
				return s.Wait()
			}

			if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
				if s.connErrLock.TryLock() {
					s.connErr = err
				}
				s.connCtxCancel()
			}
			return s.Wait()
		}
	}
}

func (s *Session) stopConn(connDone chan struct{}) {
	s.lifecycleLock.Lock()
	gracefulClose := s.state == sessionStateClosing
	if gracefulClose {
		s.lifecycleCond.Broadcast()
	} else if s.state != sessionStateClosed {
		s.state = sessionStateRecovering
		s.lifecycleCond.Broadcast()
	}
	s.lifecycleLock.Unlock()

	s.connCtxCancel()

	s.writeLock.Lock()
	conn := s.conn
	s.conn = nil
	s.connDone = nil
	s.writeLock.Unlock()
	if conn != nil && !gracefulClose {
		_ = conn.CloseNow()
	}

	if cs := websocket.CloseStatus(s.connErr); cs != -1 {
		log.Info().Int("CloseStatus", int(cs)).Msg("Disconnected")
	} else {
		log.Error().Err(s.connErr).Msg("Failed to read/write message")
	}
	s.connErrLock.Unlock()

	if gracefulClose {
		s.failPending(connDone)
		if websocket.CloseStatus(s.connErr) == websocket.StatusNormalClosure || websocket.CloseStatus(s.connErr) == websocket.StatusGoingAway {
			s.exit(nil)
		} else {
			s.exit(s.connErr)
		}
		return
	}

	s.failPending(connDone)

	s.errorMode()
}

// failPending wakes every command that was waiting on the dead connection:
// normal requests observe connDone closing, and direct reads have their
// private slots finished. Reliable requests are left waiting: their results
// are delivered through the reliable channel after the session is resumed.
func (s *Session) failPending(connDone chan struct{}) {
	if connDone != nil {
		close(connDone)
	}
	for i := range 256 {
		if slot := s.directReadSlots[i].Load(); slot != nil {
			s.finishDirectRead(uint8(i), slot, 0, ErrConnectionLost)
		}
	}
}

// waitResponse waits for the next response of a request or for the connection
// that carried the request to close. Because connDone closes only after
// readLoop has exited, a non-blocking check after <-connDone observes any
// response that arrived just before the connection dropped. A nil connDone
// returns ErrConnectionLost immediately rather than blocking indefinitely.
func (s *Session) waitResponse(clientMark uint8, connDone <-chan struct{}) (*util.Buffer, error) {
	if connDone == nil {
		return nil, ErrConnectionLost
	}
	select {
	case buf := <-s.responses[clientMark]:
		return buf, nil
	case <-connDone:
		select {
		case buf := <-s.responses[clientMark]:
			return buf, nil
		default:
			return nil, ErrConnectionLost
		}
	}
}

func (s *Session) registerDirectRead(clientMark uint8, dest []byte) *directReadSlot {
	slot := directReadSlotPool.Get().(*directReadSlot)
	slot.dest = dest
	slot.n = 0
	slot.code = 0
	s.directReadSlots[clientMark].Store(slot)
	return slot
}

func putDirectReadSlot(slot *directReadSlot) {
	slot.dest = nil
	slot.n = 0
	slot.code = 0
	slot.err = nil
	directReadSlotPool.Put(slot)
}

func (s *Session) finishDirectRead(clientMark uint8, slot *directReadSlot, code uint8, err error) {
	// Preserve read errors even after earlier frames filled part of dest.
	// Without FOPEN_DIRECT_IO, Linux FUSE can interpret a successful short
	// read as EOF and shrink the cached file size. This receive path serves
	// both cached and direct FUSE reads.
	// https://github.com/torvalds/linux/blob/2687c848e578/fs/fuse/file.c#L1012-L1016
	if code != wsfsprotocol.ErrorOK || err != nil {
		slot.n = 0
	}
	slot.code = code
	slot.err = err
	s.directReadSlots[clientMark].Store(nil)
	s.releaseClientMark(clientMark)
	slot.done <- struct{}{}
}

func (s *Session) readDirectResponse(clientMark uint8, code uint8, reader io.Reader) (bool, error) {
	slot := s.directReadSlots[clientMark].Load()
	if slot == nil {
		return false, nil
	}

	// Every status other than ErrorPartialResponse completes the command,
	// including ErrorOK and every protocol error.
	if code != wsfsprotocol.ErrorOK && code != wsfsprotocol.ErrorPartialResponse {
		_, err := io.Copy(io.Discard, reader)
		if err != nil {
			return true, err
		}
		s.finishDirectRead(clientMark, slot, code, nil)
		return true, nil
	}

	for {
		if slot.n == len(slot.dest) {
			var extra [1]byte
			n, err := reader.Read(extra[:])
			if n != 0 {
				return true, errors.New("read response exceeds destination")
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return true, err
			}
			continue
		}
		n, err := reader.Read(slot.dest[slot.n:])
		slot.n += n
		if err == io.EOF {
			break
		}
		if err != nil {
			return true, err
		}
	}
	if code == wsfsprotocol.ErrorPartialResponse {
		return true, nil
	}
	s.finishDirectRead(clientMark, slot, code, nil)
	return true, nil
}

func (s *Session) requireWrite() (<-chan struct{}, bool) {
	return s.requireWriteLocked(nil)
}

func (s *Session) requireWriteOn(expected <-chan struct{}) bool {
	_, ok := s.requireWriteLocked(expected)
	return ok
}

func (s *Session) requireWriteLocked(expected <-chan struct{}) (<-chan struct{}, bool) {
	s.writeLock.Lock()

	if s.conn == nil || (expected != nil && s.connDone != expected) {
		s.writeLock.Unlock()
		return nil, false
	}

	conn := s.conn
	connDone := s.connDone
	writer, err := conn.Writer(context.Background(), websocket.MessageBinary)
	if err != nil {
		if s.connErrLock.TryLock() {
			s.connErr = err
		}
		s.conn = nil
		s.connDone = nil
		_ = conn.CloseNow()
		s.connCtxCancel()
		s.writeLock.Unlock()
		return nil, false
	}
	s.writer = writer
	return connDone, true
}

func (s *Session) writeDone(err error) {
	w := s.writer
	s.writer = nil
	if err != nil && w != nil {
		w.Abort()
	}
	s.writeBuf = s.writeBuf[:0]
	if err != nil {
		if s.connErrLock.TryLock() {
			s.connErr = err
		}
		conn := s.conn
		s.conn = nil
		s.connDone = nil
		if conn != nil {
			_ = conn.CloseNow()
		}
		s.connCtxCancel()
	}
	s.writeLock.Unlock()
}

// beginRequest is the internal entry point. It performs no activity
// accounting: the reliable-response consumer and the cursor advance use it so
// that an idle session does not look active.
func (s *Session) beginRequest(clientMark uint8, cmd uint8) (<-chan struct{}, bool) {
	connDone, ok := s.requireWrite()
	if !ok {
		return nil, false
	}
	s.writeBuf = append(s.writeBuf[:0], clientMark, cmd)
	return connDone, true
}

// beginStreamRequest starts a subsequent frame on a stream that is bound to
// the connection identified by expectedConnDone.
func (s *Session) beginStreamRequest(clientMark uint8, cmd uint8, expectedConnDone <-chan struct{}) bool {
	if !s.requireWriteOn(expectedConnDone) {
		return false
	}
	s.writeBuf = append(s.writeBuf[:0], clientMark, cmd)
	return true
}

// beginUserRequest is the entry point of every command that comes from the
// filesystem. It counts the request so that the periodic fallback can break a
// stale reliable channel after inactivity.
func (s *Session) beginUserRequest(clientMark uint8, cmd uint8) (<-chan struct{}, bool) {
	s.requestsSinceTick.Add(1)
	return s.beginRequest(clientMark, cmd)
}

func (s *Session) readLoop(conn *websocket.Conn, connDone chan struct{}) {
	defer func() {
		if err := util.RecoverValue(recover()); err != nil {
			log.Error().Err(err).Msg("Read loop panic")
			if s.connErrLock.TryLock() {
				s.connErr = err
			}
		}
		s.stopConn(connDone)
	}()

	for {
		msgType, reader, err := conn.Reader(context.Background())

		if err != nil {
			if s.connErrLock.TryLock() {
				s.connErr = err
			}
			return
		}
		if msgType != websocket.MessageBinary {
			log.Warn().Msg("Message type is not binary")
		}

		var header [2]byte
		_, err = io.ReadFull(reader, header[:])
		if err != nil {
			log.Error().Err(err).Msg("Failed to read message")
			if s.connErrLock.TryLock() {
				s.connErr = err
			}
			return
		}

		if header[1] == wsfsprotocol.ErrorNotifyPush {
			// A server push on a channel, not a command response. Only the
			// reliable response channel exists today.
			if _, err := io.Copy(io.Discard, reader); err != nil {
				if s.connErrLock.TryLock() {
					s.connErr = err
				}
				return
			}
			s.notifiedSinceTick.Store(true)
			s.pokeReliable()
			continue
		}

		clientMark := header[0]
		if handled, readErr := s.readDirectResponse(clientMark, header[1], reader); handled {
			if readErr != nil {
				if s.connErrLock.TryLock() {
					s.connErr = readErr
				}
				return
			}
			continue
		}

		buf := bufPool.Get().(*util.Buffer)
		buf.Reset()
		_, _ = buf.Write(header[:])
		_, err = io.Copy(buf, reader)
		if err != nil {
			bufPool.Put(buf)
			if s.connErrLock.TryLock() {
				s.connErr = err
			}
			return
		}
		s.responses[clientMark] <- buf
	}
}

func (s *Session) errorMode() {
	log.Warn().Msg("Error mode activated")

	if s.reDial == nil {
		log.Warn().Msg("Connection redial not configed")
		s.exit(errors.New("recovery failed"))
		return
	}

	log.Info().Msg("Try recovery session")
	conn, err := s.reDial()
	if err != nil {
		s.exit(err)
		return
	}
	log.Info().Msg("Reconnected to server")

	s.takeConn(conn)
	s.lifecycleLock.Lock()
	if s.state == sessionStateRecovering {
		s.state = sessionStateRunning
		s.lifecycleCond.Broadcast()
	}
	s.lifecycleLock.Unlock()
	// Drain what the server buffered while the connection was gone and decide
	// which reliable requests must be sent again.
	s.pokeReliable()
}
