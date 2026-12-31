package session

import (
	"bytes"
	"errors"
	"testing"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"
)

func newDirectReadTestSession(t *testing.T, clientMark uint8) *Session {
	t.Helper()
	s, err := NewSession(nil, 0, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	s.marks[clientMark].Lock()
	s.lifecycleLock.Lock()
	s.activeReqs = 1
	s.lifecycleLock.Unlock()
	return s
}

func TestDirectReadSlotAccumulatesPartialResponses(t *testing.T) {
	s := newDirectReadTestSession(t, 17)
	dest := make([]byte, 10)
	slot := s.registerDirectRead(17, dest)

	handled, err := s.readDirectResponse(17, wsfsprotocol.ErrorPartialResponse, bytes.NewReader([]byte("hello")))
	if !handled || err != nil {
		t.Fatalf("partial response = handled:%v err:%v", handled, err)
	}
	handled, err = s.readDirectResponse(17, wsfsprotocol.ErrorOK, bytes.NewReader([]byte("world")))
	if !handled || err != nil {
		t.Fatalf("final response = handled:%v err:%v", handled, err)
	}
	<-slot.done
	if slot.n != 10 || slot.code != wsfsprotocol.ErrorOK {
		t.Fatalf("result = n:%d code:%d", slot.n, slot.code)
	}
	if got, want := string(dest), "helloworld"; got != want {
		t.Fatalf("destination = %q, want %q", got, want)
	}
	putDirectReadSlot(slot)
	if !s.marks[17].TryLock() {
		t.Fatal("read loop did not release mark after final response")
	}
	s.marks[17].Unlock()
}

func TestDirectReadSlotDrainsErrorResponse(t *testing.T) {
	s := newDirectReadTestSession(t, 18)
	slot := s.registerDirectRead(18, make([]byte, 8))

	handled, err := s.readDirectResponse(18, wsfsprotocol.ErrorInvalidFD, bytes.NewReader([]byte("bad descriptor")))
	if !handled || err != nil {
		t.Fatalf("error response = handled:%v err:%v", handled, err)
	}
	<-slot.done
	if slot.n != 0 || slot.code != wsfsprotocol.ErrorInvalidFD {
		t.Fatalf("result = n:%d code:%d", slot.n, slot.code)
	}
	putDirectReadSlot(slot)
}

func TestDirectReadSlotErrorAfterPartialResponse(t *testing.T) {
	s := newDirectReadTestSession(t, 18)
	slot := s.registerDirectRead(18, make([]byte, 8))
	if _, err := s.readDirectResponse(18, wsfsprotocol.ErrorPartialResponse, bytes.NewReader([]byte("abc"))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.readDirectResponse(18, wsfsprotocol.ErrorIO, bytes.NewReader([]byte("read failed"))); err != nil {
		t.Fatal(err)
	}
	<-slot.done
	defer putDirectReadSlot(slot)
	if slot.n != 0 || slot.code != wsfsprotocol.ErrorIO || slot.err != nil {
		t.Fatalf("result = n:%d code:%d err:%v", slot.n, slot.code, slot.err)
	}
}

func TestDirectReadSlotRejectsOverflow(t *testing.T) {
	s := newDirectReadTestSession(t, 19)
	slot := s.registerDirectRead(19, make([]byte, 3))

	handled, err := s.readDirectResponse(19, wsfsprotocol.ErrorOK, bytes.NewReader([]byte("four")))
	if !handled || err == nil {
		t.Fatalf("overflow = handled:%v err:%v", handled, err)
	}
	s.finishDirectRead(19, slot, wsfsprotocol.ErrorIO, nil)
	<-slot.done
	putDirectReadSlot(slot)
}

func TestDirectReadSlotFinishesOnConnectionError(t *testing.T) {
	s := newDirectReadTestSession(t, 20)
	slot := s.registerDirectRead(20, make([]byte, 4))
	if _, err := s.readDirectResponse(20, wsfsprotocol.ErrorPartialResponse, bytes.NewReader([]byte("abc"))); err != nil {
		t.Fatal(err)
	}
	connDone := make(chan struct{})
	s.failPending(connDone)
	<-slot.done
	if slot.n != 0 || slot.err != ErrConnectionLost {
		t.Fatalf("result = (%d, %v), want (0, ErrConnectionLost)", slot.n, slot.err)
	}
	if s.directReadSlots[20].Load() != nil {
		t.Fatal("connection shutdown left direct read slot registered")
	}
	select {
	case <-connDone:
	default:
		t.Fatal("failPending did not close connDone")
	}
	select {
	case rsp := <-s.responses[20]:
		if rsp != nil {
			bufPool.Put(rsp)
		}
		t.Fatal("connection shutdown also queued a buffered response")
	default:
	}
	putDirectReadSlot(slot)
}

func TestWaitResponseReturnsConnectionLostWhenConnCloses(t *testing.T) {
	s := newDirectReadTestSession(t, 21)
	defer s.releaseClientMark(21)

	connDone := make(chan struct{})
	s.failPending(connDone)

	rsp, err := s.waitResponse(21, connDone)
	if !errors.Is(err, ErrConnectionLost) || rsp != nil {
		t.Fatalf("waitResponse = (%v, %v), want (nil, ErrConnectionLost)", rsp, err)
	}
}

func TestWaitResponsePrefersBufferedResponseOverClosedConn(t *testing.T) {
	s := newDirectReadTestSession(t, 22)
	defer s.releaseClientMark(22)

	buf := bufPool.Get().(*util.Buffer)
	buf.Reset()
	_, _ = buf.Write([]byte{22, wsfsprotocol.ErrorOK})
	s.responses[22] <- buf

	connDone := make(chan struct{})
	s.failPending(connDone)

	got, err := s.waitResponse(22, connDone)
	if err != nil {
		t.Fatalf("waitResponse returned error %v despite buffered response", err)
	}
	if got != buf {
		t.Fatalf("waitResponse returned unexpected buffer")
	}
	bufPool.Put(got)
}

func TestWaitResponseMarkReuseIsolatedAcrossConnections(t *testing.T) {
	s := newDirectReadTestSession(t, 23)

	// Connection 1 fails without queuing anything in responses[23].
	connDone1 := make(chan struct{})
	s.failPending(connDone1)
	if rsp, err := s.waitResponse(23, connDone1); !errors.Is(err, ErrConnectionLost) || rsp != nil {
		t.Fatalf("conn1 waitResponse = (%v, %v), want (nil, ErrConnectionLost)", rsp, err)
	}
	s.releaseClientMark(23)

	// Connection 2 reuses mark 23 with a fresh connDone2.
	s.marks[23].Lock()
	s.lifecycleLock.Lock()
	s.activeReqs = 1
	s.lifecycleLock.Unlock()
	defer s.releaseClientMark(23)

	connDone2 := make(chan struct{})
	buf := bufPool.Get().(*util.Buffer)
	buf.Reset()
	_, _ = buf.Write([]byte{23, wsfsprotocol.ErrorOK})
	s.responses[23] <- buf

	got, err := s.waitResponse(23, connDone2)
	if err != nil || got != buf {
		t.Fatalf("conn2 waitResponse = (%v, %v), want (%v, nil)", got, err, buf)
	}
	bufPool.Put(got)
}

func TestWriteStreamAbortAndReleaseDrainsBufferedErrors(t *testing.T) {
	s := newDirectReadTestSession(t, 24)
	connDone := make(chan struct{})
	ws := &WriteStream{
		session:    s,
		clientMark: 24,
		connDone:   connDone,
		closed:     true,
	}

	// Simulate two error frames sent by the server before the dead connection's
	// readLoop exits and closes connDone.
	go func() {
		for range 2 {
			buf := bufPool.Get().(*util.Buffer)
			buf.Reset()
			_, _ = buf.Write([]byte{24, wsfsprotocol.ErrorIO})
			s.responses[24] <- buf
		}
		s.failPending(connDone)
	}()

	ws.abortAndRelease()

	if !s.marks[24].TryLock() {
		t.Fatal("abortAndRelease did not release mark")
	}
	s.marks[24].Unlock()
	select {
	case rsp := <-s.responses[24]:
		if rsp != nil {
			bufPool.Put(rsp)
		}
		t.Fatal("abortAndRelease left buffered response behind")
	default:
	}
}

func TestWaitResponseNilConnDoneReturnsConnectionLost(t *testing.T) {
	s := newDirectReadTestSession(t, 25)
	defer s.releaseClientMark(25)

	rsp, err := s.waitResponse(25, nil)
	if !errors.Is(err, ErrConnectionLost) || rsp != nil {
		t.Fatalf("waitResponse(nil) = (%v, %v), want (nil, ErrConnectionLost)", rsp, err)
	}
}

func TestWriteStreamCloseConsumesTrailingOKAfterErrorUnknown(t *testing.T) {
	s := newDirectReadTestSession(t, 26)
	defer s.releaseClientMark(26)

	connDone := make(chan struct{})
	ws := &WriteStream{
		session:    s,
		clientMark: 26,
		connDone:   connDone,
		closed:     true,
	}

	// Simulate the server sending a chunk ErrorUnknown followed by the
	// mandatory trailing RspWriteStreamClose (ErrorOK) after IsEnd.
	go func() {
		errBuf := bufPool.Get().(*util.Buffer)
		errBuf.Reset()
		_, _ = errBuf.Write([]byte{26, wsfsprotocol.ErrorUnknown})
		_ = (wsfsprotocol.RspError{Desc: "syscall error"}).WriteToBuffer(errBuf)
		s.responses[26] <- errBuf

		okBuf := bufPool.Get().(*util.Buffer)
		okBuf.Reset()
		_, _ = okBuf.Write([]byte{26, wsfsprotocol.ErrorOK})
		_ = (wsfsprotocol.RspWriteStreamClose{Written: 4096}).WriteToBuffer(okBuf)
		s.responses[26] <- okBuf
	}()

	written, code, desc := ws.waitCloseResponse()
	if code != wsfsprotocol.ErrorOK || written != 4096 || desc != "" {
		t.Fatalf("waitCloseResponse = (%d, %d, %q), want (4096, ErrorOK, \"\")", written, code, desc)
	}
	if errCode, errDesc := ws.WriteError(); errCode != wsfsprotocol.ErrorUnknown || errDesc != "syscall error" {
		t.Fatalf("WriteError = (%d, %q), want (ErrorUnknown, \"syscall error\")", errCode, errDesc)
	}
	select {
	case rsp := <-s.responses[26]:
		if rsp != nil {
			bufPool.Put(rsp)
		}
		t.Fatal("mark 26 still holds a response after Close returned")
	default:
	}
}
