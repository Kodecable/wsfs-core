package wsfs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"unsafe"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"
)

var (
	ErrSessionBusy = errors.New("wsfs: session busy")
)

const writeStreamInputBuffer = 4
const sessionFastBuffer = 32
const directIOAlignment = 4 * 1024

// Align the payload after the protocol header. Limit capacity so recycling
// a buffer cannot expose the extra bytes past the end of the frame.
func alignedBuffer(size, header int) []byte {
	raw := make([]byte, size+directIOAlignment-1)
	addr := uintptr(unsafe.Pointer(&raw[header]))
	start := int(-addr % directIOAlignment)
	return raw[start : start+size : start+size]
}

type fileHandle struct {
	fd     sfd_t
	direct bool
}

type session struct {
	// Lock is available only while the session is hibernating.
	Lock sync.Mutex

	Id       string
	Username string
	registry *SessionRegistry
	storage  *storage.Storage
	fsIds    util.FsIds

	featureOpts FeatureOptions

	inactiveCount uint32

	// this should only be read by write caller
	// read caller take another copy of conn to make sure independent
	// so writeLock's holder can set conn to nil to stop incoming write
	conn      *websocket.Conn
	writer    websocket.MessageWriter
	writeBuf  []byte
	writeLock sync.Mutex

	remoteAddr string

	connCtx       context.Context
	connCtxCancel context.CancelFunc
	connErr       error
	connErrLock   sync.Mutex

	fds          sync.Map // uint32 -> *fileHandle, unique per open
	fdLast       atomic.Uint32
	writeStreams sync.Map

	reliable *reliableRing

	// lockHandles carries the kernel descriptions that hold the locks of one
	// (file, owner) pair. It is used on Unix only. lockHandlesMu guards the
	// reference counts and the map itself.
	lockHandlesMu sync.Mutex
	lockHandles   sync.Map
	lockFDGuard   sync.RWMutex // protects individual lock operations against Close
	lockWaitOpts  lockWaitOptions
	lockWaits     lockWaitQueue
	lockWaitDone  chan struct{}
	lockWaitGroup sync.WaitGroup

	cmdGroup      errgroup.Group
	reliableGroup errgroup.Group
	fastBuffers   chan []byte
}

func newSession(registry *SessionRegistry, id string, username string, storage *storage.Storage, fsIds util.FsIds, featureOpts FeatureOptions) *session {
	s := &session{
		Id:           id,
		Username:     username,
		registry:     registry,
		storage:      storage,
		fsIds:        fsIds,
		featureOpts:  featureOpts,
		fastBuffers:  make(chan []byte, sessionFastBuffer),
		reliable:     newReliableRing(),
		lockWaitDone: make(chan struct{}),
	}
	s.cmdGroup.SetLimit(64)
	s.reliableGroup.SetLimit(64)
	for range cap(s.fastBuffers) {
		s.fastBuffers <- alignedBuffer(wsfsprotocol.MaxCommandLength, 0)
	}
	return s
}

func (s *session) acquireFastBuffer() []byte {
	return <-s.fastBuffers
}

func (s *session) releaseFastBuffer(buf []byte) {
	s.fastBuffers <- buf[:cap(buf)]
}

func (s *session) newFD(sfd sfd_t, direct bool) uint32 {
	handle := &fileHandle{fd: sfd, direct: direct}
	var fd uint32
	for {
		fd = s.fdLast.Add(1)
		if _, loaded := s.fds.LoadOrStore(fd, handle); !loaded {
			break
		}
	}
	return fd
}

func (s *session) loadFD(fd uint32) (*fileHandle, bool) {
	raw, ok := s.fds.Load(fd)
	if !ok {
		return nil, false
	}
	return raw.(*fileHandle), true
}

func (s *session) takeConn(conn *websocket.Conn, remoteAddr string) {
	conn.SetReadLimit(int64(wsfsprotocol.MaxCommandLength))
	s.writeLock.Lock()
	s.conn = conn
	s.remoteAddr = remoteAddr
	s.connCtx, s.connCtxCancel = context.WithCancel(context.Background())
	s.writeLock.Unlock()
	go s.readLoop(conn)
}

func (s *session) stopConn() {
	s.connCtxCancel()

	s.writeLock.Lock()
	conn := s.conn
	s.conn = nil
	s.writeLock.Unlock()

	connErr := s.connErr
	closeStatus := websocket.CloseStatus(connErr)
	gracefulClose := closeStatus == websocket.StatusNormalClosure || closeStatus == websocket.StatusGoingAway
	if conn != nil && closeStatus == -1 {
		_ = conn.CloseNow()
	}
	s.clearWriteStreams()
	s.connErrLock.Unlock()

	if gracefulClose {
		log.Info().Str("From", s.remoteAddr).Str("Id", s.Id).Msg("Session closed")
		s.registry.destroySession(s)
		return
	}

	_ = s.cmdGroup.Wait()
	log.Error().Str("From", s.remoteAddr).Str("Id", s.Id).Err(connErr).Msg("Failed to read/write message")
	log.Info().Str("From", s.remoteAddr).Str("Id", s.Id).Msg("Session hibernated")

	s.inactiveCount = 0
	s.Lock.Unlock()
}

func (s *session) clearWriteStreams() {
	s.writeStreams.Range(func(key, value any) bool {
		value.(*writeStream).closeInput()
		s.writeStreams.Delete(key)
		return true
	})
}

func (s *session) clearFDs() {
	s.fds.Range(func(key, value any) bool {
		s.fds.Delete(key)
		closeSFD(value.(*fileHandle).fd)
		return true
	})
	s.clearLockHandles()
}

type writeStreamInput struct {
	data    []byte
	dataBuf []byte
	isEnd   bool
}

type writeStream struct {
	session    *session
	clientMark uint8
	input      chan writeStreamInput
	closeOnce  sync.Once
	ended      bool // accessed only by the read loop
}

func (ws *writeStream) enqueue(msg writeStreamInput) {
	ws.ended = msg.isEnd
	ws.input <- msg
}

func (ws *writeStream) closeInput() {
	ws.closeOnce.Do(func() {
		close(ws.input)
	})
}

func (ws *writeStream) releaseInput(msg writeStreamInput) {
	if msg.dataBuf != nil {
		ws.session.releaseFastBuffer(msg.dataBuf)
	}
}

func (ws *writeStream) run(fd sfd_t, offset uint64) {
	defer ws.session.writeStreams.Delete(ws.clientMark)

	var writtenTotal uint64
	writeErrSent := false
	for msg := range ws.input {
		if len(msg.data) > 0 && !writeErrSent {
			written, errCode, errDesc, ok := writeStreamWriteChunk(fd, offset, msg.data)
			offset += written
			writtenTotal += written
			if !ok {
				writeErrSent = true
				ws.session.writeRspError(ws.clientMark, errCode, errDesc)
			}
		}

		ws.releaseInput(msg)

		if msg.isEnd {
			ws.session.writeRspWriteStreamClose(ws.clientMark, writtenTotal)
			return
		}
	}
}

func (s *session) loadWriteStream(clientMark uint8) (*writeStream, bool) {
	v, ok := s.writeStreams.Load(clientMark)
	if !ok {
		return nil, false
	}
	return v.(*writeStream), true
}

func (s *session) readLoop(conn *websocket.Conn) {
	defer func() {
		var err error
		if err = util.RecoverValue(recover()); err != nil {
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
			log.Warn().Str("From", s.remoteAddr).Msg("Message type is not binary")
		}

		err = s.dispatchCommand(reader)
		if err != nil {
			if s.connErrLock.TryLock() {
				s.connErr = err
			}
			return
		}
	}
}

func (s *session) requireWrite() (ok bool) {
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

func (s *session) writeDone(err error) {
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

func (s *session) write(d []byte) {
	if !s.requireWrite() {
		return
	}
	err := s.writer.WriteAndClose(d)
	s.writeDone(err)
}

func (s *session) beginRsp(clientMark uint8, ec uint8) bool {
	if !s.requireWrite() {
		return false
	}
	s.writeBuf = append(s.writeBuf[:0], clientMark, ec)
	return true
}

func (s *session) writeRspOK(clientMark uint8) {
	if s.beginRsp(clientMark, wsfsprotocol.ErrorOK) {
		err := s.writer.WriteAndClose(s.writeBuf)
		s.writeDone(err)
	}
}

func (s *session) writeRspError(clientMark uint8, ec uint8, desc string) {
	if !s.beginRsp(clientMark, ec) {
		return
	}
	if len(desc) > wsfsprotocol.MaxErrorDescLength {
		desc = desc[:wsfsprotocol.MaxErrorDescLength]
	}
	err := wsfsprotocol.RspError{Desc: desc}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
}
