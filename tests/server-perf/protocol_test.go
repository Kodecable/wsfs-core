//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"testing"

	"golang.org/x/sys/unix"
)

func pair(t *testing.T) (*session, socket) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fds[0]); unix.Close(fds[1]) })
	for _, fd := range fds {
		if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 1}); err != nil {
			t.Fatal(err)
		}
	}
	return &session{sock: socket(fds[0]), reader: bufio.NewReader(socket(fds[0])), masks: bufio.NewReader(bytes.NewReader([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}))}, socket(fds[1])
}

func TestMaskedRequests(t *testing.T) {
	s, peer := pair(t)
	s.fd = 123
	s.path = "/dir"
	for i, op := range []byte{read, readAt, writeAt, readDir, getAttr} {
		s.op = op
		if err := s.send(t.Context(), 6, 31, 2); err != nil {
			t.Fatal(err)
		}
		size := []int{14, 22, 14 + blockSize, 4 + len(s.path), 4 + len(s.path)}[i]
		h := 2
		if size >= 126 {
			h = 4
		}
		a := make([]byte, h+4+size)
		if _, err := io.ReadFull(peer, a); err != nil {
			t.Fatal(err)
		}
		if a[0] != 0x82 || a[1]&128 == 0 || a[h] != byte(1+4*i) {
			t.Fatal("invalid FIN, opcode or mask")
		}
		if h == 2 && int(a[1]&127) != size || h == 4 && (a[1] != 254 || int(binary.BigEndian.Uint16(a[2:])) != size) {
			t.Fatal("bad frame length")
		}
		p := a[h+4:]
		for j := range p {
			p[j] ^= a[h+j%4]
		}
		if p[0] != 6 || p[1] != op {
			t.Fatal("bad header")
		}
		if op == readDir || op == getAttr {
			if int(le.Uint16(p[2:])) != len(s.path) || string(p[4:]) != s.path {
				t.Fatal("wrong path")
			}
			continue
		}
		if le.Uint32(p[2:]) != 123 {
			t.Fatal("bad fd")
		}
		if op != read && le.Uint64(p[6:]) != 31*blockSize {
			t.Fatal("wrong offset")
		}
		if op == writeAt {
			if le.Uint64(p[14:]) != 31 || le.Uint64(p[22:]) != 2 || le.Uint64(p[len(p)-8:]) != ^uint64(31) {
				t.Fatal("wrong write payload")
			}
		} else if le.Uint64(p[len(p)-8:]) != blockSize {
			t.Fatal("wrong read length")
		}
	}
}

func TestFragmentedResponseWithPing(t *testing.T) {
	s, peer := pair(t)
	if err := peer.writeAll([]byte{2, 2, 7, 0, 0x89, 1, 99, 0x80, 2, 8, 9}); err != nil {
		t.Fatal(err)
	}
	mark, partial, p, err := s.receive(t.Context())
	if err != nil || partial || mark != 7 || !bytes.Equal(p, []byte{8, 9}) {
		t.Fatalf("reply %d %v %v %v", mark, partial, p, err)
	}
	var pong [7]byte
	if _, err = io.ReadFull(peer, pong[:]); err != nil || pong != [7]byte{0x8a, 129, 1, 2, 3, 4, 99 ^ 1} {
		t.Fatalf("pong %v %v", pong, err)
	}
}

func TestPartialResponse(t *testing.T) {
	s, peer := pair(t)
	if err := peer.writeAll([]byte{0x82, 3, 5, statusPartial, 42, 0x82, 3, 5, statusOK, 99}); err != nil {
		t.Fatal(err)
	}
	mark, partial, p, err := s.receive(t.Context())
	if err != nil || !partial || mark != 5 || !bytes.Equal(p, []byte{42}) {
		t.Fatalf("partial reply %d %v %v %v", mark, partial, p, err)
	}
	mark, partial, p, err = s.receive(t.Context())
	if err != nil || partial || mark != 5 || !bytes.Equal(p, []byte{99}) {
		t.Fatalf("final reply %d %v %v %v", mark, partial, p, err)
	}
}

func TestRejectBadReply(t *testing.T) {
	for _, frame := range [][]byte{{130, 2, 1, 5}, {130, 1, 2}, {130, 126, 128, 1}, {130, 127}, {130, 128}, {129, 2, 1, 0}, {128, 2, 1, 0}, {130, 2, 1}} {
		s := session{reader: bufio.NewReader(bytes.NewReader(frame))}
		if _, _, _, err := s.receive(t.Context()); err == nil {
			t.Errorf("accepted %v", frame)
		}
	}
}

func TestReceiveNoAllocations(t *testing.T) {
	data := make([]byte, 4102)
	copy(data, []byte{130, 126, 16, 2})
	src := bytes.NewReader(data)
	s := session{reader: bufio.NewReaderSize(src, 65536)}
	ctx := context.Background()
	allocs := testing.AllocsPerRun(100, func() {
		src.Reset(data)
		s.reader.Reset(src)
		_, partial, p, err := s.receive(ctx)
		if err != nil || partial || len(p) != blockSize {
			t.Fatalf("partial %v length %d err %v", partial, len(p), err)
		}
	})
	if allocs != 0 {
		t.Fatalf("allocations per response %f", allocs)
	}
}
