package session

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
)

func TestDirectWriteFrames(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	frames := make(chan []int, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(int64(maxFrameSize))
		var sizes []int
		var written int
		for {
			_, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			rsp := []byte{msg[0], wsfsprotocol.ErrorOK}
			switch msg[1] {
			case wsfsprotocol.CmdOpen:
				rsp = binary.LittleEndian.AppendUint32(rsp, 7)
			case wsfsprotocol.CmdWrite:
				sizes = append(sizes, len(msg)-6)
				rsp = binary.LittleEndian.AppendUint64(rsp, uint64(len(msg)-6))
			case wsfsprotocol.CmdWriteStreamOpen:
				written = len(msg) - 14
				sizes = append(sizes, written)
				continue
			case wsfsprotocol.CmdWriteStreamData:
				written += len(msg) - 3
				sizes = append(sizes, len(msg)-3)
				if msg[2] == 0 {
					continue
				}
				rsp = binary.LittleEndian.AppendUint64(rsp, uint64(written))
			case wsfsprotocol.CmdClose:
				frames <- sizes
				sizes = nil
			default:
				t.Errorf("unexpected command %d", msg[1])
				return
			}
			if err := c.Write(ctx, websocket.MessageBinary, rsp); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(nil, 0, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	s.Start(conn)
	defer s.Close()
	// Reuse the same FD to check that Close clears the direct I/O flag.
	for _, flags := range []uint32{wsfsprotocol.O_DIRECT, 0} {
		fd, code := s.CmdOpen("/file", wsfsprotocol.O_WRONLY|flags, 0)
		if code != 0 {
			t.Fatal(code)
		}
		data := make([]byte, 65537)
		if n, code := s.CmdWrite(fd, data); n != uint64(len(data)) || code != 0 {
			t.Fatalf("write: %d %d", n, code)
		}
		if n, code := s.CmdWriteAt(fd, 0, data); n != uint64(len(data)) || code != 0 {
			t.Fatalf("writeat: %d %d", n, code)
		}
		stream, err := s.OpenWriteStream(fd, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n, code, _ := stream.Close(data); n != uint64(len(data)) || code != 0 {
			t.Fatalf("close stream: %d %d", n, code)
		}
		if code := s.CmdClose(fd); code != 0 {
			t.Fatal(code)
		}
		want := []int{
			32762, 32762, 13, // Write
			32754, 32765, 18, 0, // WriteAt and empty end frame
			0, 32765, 7, 32765, // empty open followed by Close(data)
		}
		if flags != 0 {
			want = []int{
				28672, 28672, 8193,
				28672, 28672, 8193, 0,
				0, 28672, 8192, 28673,
			}
		}
		if got := <-frames; !slices.Equal(got, want) {
			t.Fatalf("flags %#x: frames %v, want %v", flags, got, want)
		}
	}
}
