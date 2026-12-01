package session

import (
	"bytes"
	"testing"
	"wsfs-core/internal/share/wsfsprotocol"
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
	s.failPending()
	<-slot.done
	if slot.err != ErrConnectionLost {
		t.Fatalf("err = %v, want ErrConnectionLost", slot.err)
	}
	if s.directReadSlots[20].Load() != nil {
		t.Fatal("connection shutdown left direct read slot registered")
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
