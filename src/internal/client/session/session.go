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
	// loop. After a direct request is written, the read loop and its stopConn
	// defer are the only paths that remove the slot, and those paths are
	// serialized. Setup failure may race with connection shutdown, so it uses a
	// single CompareAndSwap to determine whether the caller or stopConn owns
	// cleanup. The caller returns the detached slot to directReadSlotPool only
	// after receiving its signal.
	responses       [256]chan *util.Buffer
	directReadSlots [256]atomic.Pointer[directReadSlot]
	lastMark        atomic.Uint32
	marks           [256]sync.Mutex
}

type directReadSlot struct {
	dest []byte
	n    int
	code uint8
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
	for i := range s.responses {
		s.responses[i] = make(chan *util.Buffer, 1)
	}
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
	s.conn = conn
	s.connCtx, s.connCtxCancel = context.WithCancel(context.Background())
	go s.readLoop(conn)
	if s.pingInterval > 0 {
		go s.pingLoop(conn, s.connCtx)
	}
}

func (s *Session) pingLoop(conn *websocket.Conn, ctx context.Context) {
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
		s.connCtxCancel()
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

func (s *Session) stopConn() {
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
		s.notifyAllMarksClosed()
		if websocket.CloseStatus(s.connErr) == websocket.StatusNormalClosure || websocket.CloseStatus(s.connErr) == websocket.StatusGoingAway {
			s.exit(nil)
		} else {
			s.exit(s.connErr)
		}
		return
	}

	s.notifyAllMarksError()

	s.errorMode()
}

func (s *Session) notifyAllMarksError() {
	s.notifyAllMarksWithDesc("Session error mode")
}

func (s *Session) notifyAllMarksClosed() {
	s.notifyAllMarksWithDesc("Session closed")
}

func (s *Session) notifyAllMarksWithDesc(desc string) {
	if len(desc) > wsfsprotocol.MaxErrorDescLength {
		desc = desc[:wsfsprotocol.MaxErrorDescLength]
	}
	for i := range 256 {
		if s.marks[i].TryLock() {
			s.marks[i].Unlock()
			continue
		}
		if slot := s.directReadSlots[i].Load(); slot != nil {
			s.finishDirectRead(uint8(i), slot, wsfsprotocol.ErrorIO)
			continue
		}

		buf := bufPool.Get().(*util.Buffer)
		buf.Reset()
		buf.Write([]byte{uint8(i), wsfsprotocol.ErrorIO})
		if err := (wsfsprotocol.RspError{Desc: desc}).WriteToBuffer(buf); err != nil {
			buf.Reset()
			buf.Write([]byte{uint8(i), wsfsprotocol.ErrorIO})
			_ = (wsfsprotocol.RspError{Desc: "bad synthetic error response"}).WriteToBuffer(buf)
		}
		s.responses[i] <- buf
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
	directReadSlotPool.Put(slot)
}

// cancelDirectReadSetup handles the only slot-removal race outside the read
// loop: requireWrite may fail while its CloseNow concurrently starts stopConn.
// A direct request has not been sent, so either path may finish the slot.
func (s *Session) cancelDirectReadSetup(clientMark uint8, slot *directReadSlot) {
	if s.directReadSlots[clientMark].CompareAndSwap(slot, nil) {
		s.releaseClientMark(clientMark)
	} else {
		<-slot.done
	}
	putDirectReadSlot(slot)
}

func (s *Session) finishDirectRead(clientMark uint8, slot *directReadSlot, code uint8) {
	slot.code = code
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
		s.finishDirectRead(clientMark, slot, code)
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
	s.finishDirectRead(clientMark, slot, code)
	return true, nil
}

func (s *Session) requireWrite() (ok bool) {
	s.writeLock.Lock()

	if s.conn == nil {
		s.writeLock.Unlock()
		return false
	}

	conn := s.conn
	writer, err := conn.Writer(context.Background(), websocket.MessageBinary)
	if err != nil {
		if s.connErrLock.TryLock() {
			s.connErr = err
		}
		s.conn = nil
		_ = conn.CloseNow()
		s.connCtxCancel()
		s.writeLock.Unlock()
		return false
	}
	s.writer = writer
	return true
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
		if conn != nil {
			_ = conn.CloseNow()
		}
		s.connCtxCancel()
	}
	s.writeLock.Unlock()
}

func (s *Session) beginRequest(clientMark uint8, cmd uint8) (ok bool) {
	if !s.requireWrite() {
		return false
	}
	s.writeBuf = append(s.writeBuf[:0], clientMark, cmd)
	return true
}

func (s *Session) readLoop(conn *websocket.Conn) {
	defer func() {
		if err := util.RecoverValue(recover()); err != nil {
			log.Error().Err(err).Msg("Read loop panic")
			if s.connErrLock.TryLock() {
				s.connErr = err
			}
		}
		s.stopConn()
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
}
