package wsfs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

func TestReadResponses(t *testing.T) {
	s := lockTestSession(t)
	conn := resumeLockSession(t, s)
	defer hibernateLockSession(t, s, conn)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type step struct {
		data string
		err  error
	}
	type response struct {
		code uint8
		data string
	}
	const ok = wsfsprotocol.ErrorOK
	const partial = wsfsprotocol.ErrorPartialResponse
	for _, tt := range []struct {
		name  string
		size  uint64
		steps []step
		want  []response
	}{
		{"zero request", 0, nil, []response{{ok, ""}}},
		{"empty file", 8, []step{{"", io.EOF}}, []response{{ok, ""}}},
		{"EOF after short read", 8, []step{{"ab", nil}, {"c", io.EOF}}, []response{{ok, "abc"}}},
		{"EOF on boundary", 8, []step{{"abcd", nil}, {"", io.EOF}}, []response{{partial, "abcd"}, {ok, ""}}},
		{"full chunk with EOF", 8, []step{{"abcd", io.EOF}}, []response{{ok, "abcd"}}},
		{"three retries per chunk", 8, []step{{"a", nil}, {"b", nil}, {"c", nil}, {"d", nil}, {"e", nil}, {"f", nil}, {"g", nil}, {"h", nil}}, []response{{partial, "abcd"}, {ok, "efgh"}}},
		{"retry limit", 8, []step{{"abcd", nil}, {"e", nil}, {"f", nil}, {"g", nil}, {"", nil}}, []response{{partial, "abcd"}, {wsfsprotocol.ErrorBusy, ""}}},
		{"error with data", 8, []step{{"a", syscall.EIO}}, []response{{wsfsprotocol.ErrorIO, ""}}},
		{"error after partial", 8, []step{{"abcd", nil}, {"e", nil}, {"", syscall.EIO}}, []response{{partial, "abcd"}, {wsfsprotocol.ErrorIO, ""}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			next := uint64(17)
			s.sendRead(1, next, tt.size, 4, func(p []byte, off uint64) (int, error) {
				if calls >= len(tt.steps) || off != next {
					t.Fatalf("unexpected read %d at %d, expected offset %d", calls, off, next)
				}
				st := tt.steps[calls]
				calls++
				next += uint64(len(st.data))
				return copy(p, st.data), st.err
			})
			if calls != len(tt.steps) {
				t.Fatalf("got %d calls, want %d", calls, len(tt.steps))
			}
			for _, want := range tt.want {
				_, msg, err := conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(msg) < 2 || msg[0] != 1 || msg[1] != want.code {
					t.Fatalf("got frame %v, want code %d", msg, want.code)
				}
				if (want.code == ok || want.code == partial) && string(msg[2:]) != want.data {
					t.Fatalf("got %q, want %q", msg[2:], want.data)
				}
			}
		})
	}
}

func TestDirectReadUnalignedEOF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tail")
	if err := os.WriteFile(path, make([]byte, 5000), 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECT, 0)
	if err == syscall.EINVAL || err == syscall.EOPNOTSUPP {
		t.Skip("filesystem does not support O_DIRECT")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	h := fileHandle{fd: sfd_t(fd), direct: true}
	buf := alignedBuffer(8192, 0)
	for _, positioned := range []bool{true, false} {
		n, err := h.read(buf, 0, positioned)
		if n != 5000 || err != io.EOF {
			t.Fatalf("positioned=%v: got (%d,%v), want (5000,EOF)", positioned, n, err)
		}
	}
}
