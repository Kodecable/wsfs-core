//go:build linux

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	protocol           = "WSFS.draft.12"
	maxMsgSize         = 32 << 10
	read          byte = 3
	readDir       byte = 4
	getAttr       byte = 9
	readAt        byte = 17
	writeAt       byte = 18
	statusOK      byte = 0
	statusPartial byte = 1
	fileInfoSize       = 89
)

// Use a blocking socket throughout the data path. Set kernel timeouts so
// a stalled peer cannot keep the runner blocked indefinitely.
type socket int

func (fd socket) Read(p []byte) (int, error) {
	for {
		n, err := unix.Read(int(fd), p)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 && len(p) > 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

func (fd socket) writeAll(p []byte) error {
	for len(p) > 0 {
		n, err := unix.Write(int(fd), p)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

type session struct {
	sock           socket
	reader, masks  *bufio.Reader
	random         *os.File
	fd             uint32
	op             byte
	path           string
	tx             [14 + blockSize]byte
	wire           [8 + 14 + blockSize]byte
	rx             [maxMsgSize]byte
	controlPayload [125]byte
	versions       []uint64
}

func (s *session) close() {
	unix.Close(int(s.sock))
	if s.random != nil {
		s.random.Close()
	}
}

func connect(ctx context.Context, addr string) (*session, error) {
	a, err := netip.ParseAddrPort(addr)
	if err != nil || !a.Addr().Is4() || !a.Addr().IsLoopback() {
		return nil, fmt.Errorf("invalid loopback address %q", addr)
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	s := &session{sock: socket(fd)}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	for _, opt := range []int{unix.SO_RCVTIMEO, unix.SO_SNDTIMEO} {
		if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, opt, &unix.Timeval{Sec: 5}); err != nil {
			return nil, err
		}
	}
	if err = unix.SetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_NODELAY, 1); err != nil {
		return nil, err
	}
	if err = unix.Connect(fd, &unix.SockaddrInet4{Port: int(a.Port()), Addr: a.Addr().As4()}); err != nil {
		return nil, err
	}
	s.random, err = os.Open("/dev/urandom")
	if err != nil {
		return nil, err
	}
	s.reader = bufio.NewReaderSize(s.sock, 64<<10)
	s.masks = bufio.NewReaderSize(s.random, 64<<10)
	if err = s.upgrade(addr); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *session) openFile(ctx context.Context, path string) error {
	// Open path O_RDWR without creation or truncation.
	p := s.tx[:]
	p[0], p[1] = 255, 1
	le.PutUint16(p[2:], uint16(len(path)))
	copy(p[4:], path)
	off := 4 + len(path)
	le.PutUint32(p[off:], 2)   // O_RDWR
	le.PutUint32(p[off+4:], 0) // FMode
	reply, err := s.control(ctx, p[:off+8], 4)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	s.fd = le.Uint32(reply)
	return nil
}

func (s *session) upgrade(addr string) error {
	var nonce [16]byte
	rand.Read(nonce[:])
	key := base64.StdEncoding.EncodeToString(nonce[:])
	req := fmt.Sprintf("GET /?wsfs HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Protocol: %s\r\n\r\n", addr, key, protocol)
	if err := s.sock.writeAll([]byte(req)); err != nil {
		return err
	}
	resp, err := http.ReadResponse(s.reader, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	upgrade := false
	for _, token := range strings.Split(resp.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "Upgrade") {
			upgrade = true
		}
	}
	if resp.StatusCode != http.StatusSwitchingProtocols || !upgrade || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") ||
		resp.Header.Get("Sec-WebSocket-Protocol") != protocol || resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(digest[:]) {
		return fmt.Errorf("invalid WSFS upgrade: %s", resp.Status)
	}
	return nil
}

// Every request is one masked FIN frame. Keep tx unmasked for reuse.
func (s *session) frame(ctx context.Context, opcode byte, p []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a := s.wire[:]
	if len(p) > len(a)-8 {
		return fmt.Errorf("oversized request")
	}
	a[0] = 0x80 | opcode
	h := 2
	if len(p) < 126 {
		a[1] = 0x80 | byte(len(p))
	} else {
		a[1] = 0xfe
		binary.BigEndian.PutUint16(a[2:], uint16(len(p)))
		h = 4
	}
	key := a[h : h+4]
	if _, err := io.ReadFull(s.masks, key); err != nil {
		return err
	}
	for i, v := range p {
		a[h+4+i] = v ^ key[i%4]
	}
	return s.sock.writeAll(a[:h+4+len(p)])
}

func (s *session) receive(ctx context.Context) (byte, bool, []byte, error) {
	control := s.controlPayload[:]
	total := 0
	continuation := false
	for {
		if err := ctx.Err(); err != nil {
			return 0, false, nil, err
		}
		first, err := s.reader.ReadByte()
		if err != nil {
			return 0, false, nil, err
		}
		second, err := s.reader.ReadByte()
		if err != nil {
			return 0, false, nil, err
		}
		opcode, fin := first&15, first&128 != 0
		if first&0x70 != 0 || second&128 != 0 || second == 127 {
			return 0, false, nil, fmt.Errorf("invalid or oversized server frame")
		}
		n := int(second)
		if opcode >= 8 {
			if !fin || n > 125 {
				return 0, false, nil, fmt.Errorf("invalid control frame")
			}
			if _, err := io.ReadFull(s.reader, control[:n]); err != nil {
				return 0, false, nil, err
			}
			switch opcode {
			case 8:
				return 0, false, nil, fmt.Errorf("server closed websocket")
			case 9:
				if err := s.frame(ctx, 10, control[:n]); err != nil {
					return 0, false, nil, err
				}
			case 10:
			default:
				return 0, false, nil, fmt.Errorf("unexpected control opcode %d", opcode)
			}
			continue
		}
		if (!continuation && opcode != 2) || (continuation && opcode != 0) {
			return 0, false, nil, fmt.Errorf("unexpected data opcode %d", opcode)
		}
		if n == 126 {
			hi, err := s.reader.ReadByte()
			if err != nil {
				return 0, false, nil, err
			}
			lo, err := s.reader.ReadByte()
			if err != nil {
				return 0, false, nil, err
			}
			n = int(hi)<<8 | int(lo)
			if n < 126 {
				return 0, false, nil, fmt.Errorf("invalid extended length")
			}
		}
		if n > len(s.rx)-total {
			return 0, false, nil, fmt.Errorf("oversized response")
		}
		if _, err := io.ReadFull(s.reader, s.rx[total:total+n]); err != nil {
			return 0, false, nil, err
		}
		total += n
		if fin {
			break
		}
		continuation = true
	}
	if total < 2 {
		return 0, false, nil, fmt.Errorf("truncated response")
	}
	if s.rx[1] != statusOK && s.rx[1] != statusPartial {
		return 0, false, nil, fmt.Errorf("mark %d: WSFS error %d: %q", s.rx[0], s.rx[1], s.rx[2:total])
	}
	return s.rx[0], s.rx[1] == statusPartial, s.rx[2:total], nil
}

func (s *session) control(ctx context.Context, p []byte, size int) ([]byte, error) {
	if err := s.frame(ctx, 2, p); err != nil {
		return nil, err
	}
	mark, partial, reply, err := s.receive(ctx)
	if err != nil {
		return nil, err
	}
	if partial || mark != p[0] || len(reply) != size {
		return nil, fmt.Errorf("invalid reply to command %d", p[1])
	}
	return reply, nil
}

func (s *session) rewind(ctx context.Context) error {
	var req [15]byte
	req[0], req[1] = 255, 7 // Seek SET 0
	le.PutUint32(req[2:], s.fd)
	p, err := s.control(ctx, req[:], 8)
	if err == nil && le.Uint64(p) != 0 {
		return fmt.Errorf("seek did not rewind")
	}
	return err
}

func (s *session) closeFile(ctx context.Context) error {
	req := []byte{255, 2, 0, 0, 0, 0}
	le.PutUint32(req[2:], s.fd)
	_, err := s.control(ctx, req, 0)
	return err
}

func (s *session) send(ctx context.Context, mark byte, b int, version uint64) error {
	p := s.tx[:]
	p[0], p[1] = mark, s.op
	switch s.op {
	case read:
		le.PutUint32(p[2:], s.fd)
		le.PutUint64(p[6:], blockSize)
		p = p[:14]
	case readAt:
		le.PutUint32(p[2:], s.fd)
		le.PutUint64(p[6:], uint64(b*blockSize))
		le.PutUint64(p[14:], blockSize)
		p = p[:22]
	case writeAt:
		le.PutUint32(p[2:], s.fd)
		le.PutUint64(p[6:], uint64(b*blockSize))
		fillBlock(p[14:], b, version)
	case readDir, getAttr:
		le.PutUint16(p[2:], uint16(len(s.path)))
		copy(p[4:], s.path)
		p = p[:4+len(s.path)]
	default:
		return fmt.Errorf("unsupported op %d", s.op)
	}
	return s.frame(ctx, 2, p)
}
