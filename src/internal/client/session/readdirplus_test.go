package session

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/coder/websocket"
)

func encodeReadDirPlusFrame(t *testing.T, mark, code uint8, build func(b *util.Buffer)) []byte {
	t.Helper()
	b := util.NewBuffer(wsfsprotocol.MaxMsgSize)
	b.Write([]byte{mark, code})
	build(b)
	return append([]byte(nil), b.Done()...)
}

func appendContinueDirent(t *testing.T, b *util.Buffer, name string, mode uint32) {
	t.Helper()
	b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE})
	d := wsfsprotocol.Dirent{
		Name: name,
		FI:   wsfsprotocol.FileInfo{Mode: mode, NLink: 1},
	}
	if err := d.WriteToBuffer(b); err != nil {
		t.Fatal(err)
	}
}

func TestReadDirPlusPrefetchAbortSemantics(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		_, msg, err := c.Read(ctx)
		if err != nil {
			return
		}
		mark := msg[0]
		// ROOT: dirA, dirB, dirC
		// dirA: PREFETCH + partial item + PREFETCH_ABORT + trailing CONTINUE (must be ignored) + repeated PREFETCH_ABORT
		// dirB: PREFETCH + valid item
		// dirC: PREFETCH + partial item + PREFETCH_ABORT -> ErrorOK (must not commit dirC as empty)
		frames := [][]byte{
			encodeReadDirPlusFrame(t, mark, wsfsprotocol.ErrorPartialResponse, func(b *util.Buffer) {
				appendContinueDirent(t, b, "dirA", uint32(os.ModeDir|0o755))
				appendContinueDirent(t, b, "dirB", uint32(os.ModeDir|0o755))
				appendContinueDirent(t, b, "dirC", uint32(os.ModeDir|0o755))
			}),
			encodeReadDirPlusFrame(t, mark, wsfsprotocol.ErrorPartialResponse, func(b *util.Buffer) {
				b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH})
				appendContinueDirent(t, b, "staleA", 0o644)
				b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT})
				appendContinueDirent(t, b, "ignoredAfterAbort", 0o644)
				b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT})
			}),
			encodeReadDirPlusFrame(t, mark, wsfsprotocol.ErrorPartialResponse, func(b *util.Buffer) {
				b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH})
				appendContinueDirent(t, b, "goodB", 0o644)
			}),
			encodeReadDirPlusFrame(t, mark, wsfsprotocol.ErrorOK, func(b *util.Buffer) {
				b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH})
				appendContinueDirent(t, b, "staleC", 0o644)
				b.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT})
			}),
		}
		for _, f := range frames {
			if err := c.Write(ctx, websocket.MessageBinary, f); err != nil {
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

	list, code := s.CmdReadDirPlus("/")
	if code != wsfsprotocol.ErrorOK {
		t.Fatalf("CmdReadDirPlus code = %d, want ErrorOK", code)
	}
	if len(list) != 3 {
		t.Fatalf("len(list) = %d, want 3", len(list))
	}

	waitPrefetch(t, &list[0])
	if list[0].Child != nil {
		t.Fatalf("dirA should be aborted (uncached nil), got %v", list[0].Child)
	}
	waitPrefetch(t, &list[1])
	if len(list[1].Child) != 1 || list[1].Child[0].Name != "goodB" {
		t.Fatalf("dirB = %v, want [goodB]", list[1].Child)
	}
	waitPrefetch(t, &list[2])
	if list[2].Child != nil {
		t.Fatalf("dirC should be aborted (uncached nil), got %v", list[2].Child)
	}
}

func waitPrefetch(t *testing.T, item *DirItem) {
	t.Helper()
	select {
	case <-item.PrefetchReady():
	case <-time.After(time.Second):
		t.Fatalf("prefetch for %q did not finish", item.Name)
	}
}

func TestReadDirPlusSections(t *testing.T) {
	const (
		start = wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH
		abort = wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT
	)
	for _, tc := range []struct {
		name    string
		markers []byte
		final   uint8
		empty   [3]bool
	}{
		{"root only", nil, wsfsprotocol.ErrorOK, [3]bool{}},
		{"empty then unvisited", []byte{start}, wsfsprotocol.ErrorOK, [3]bool{true}},
		{"abort before first", []byte{abort, start}, wsfsprotocol.ErrorOK, [3]bool{true}},
		{"consecutive failures", []byte{start, abort, start, abort, start}, wsfsprotocol.ErrorOK, [3]bool{false, false, true}},
		{"interrupted after commit", []byte{start, start}, wsfsprotocol.ErrorIO, [3]bool{true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := make(chan readDirPlusResult, 1)
			p := readDirPlusParser{rootCh: root}
			buf := util.NewBuffer(wsfsprotocol.MaxMsgSize)
			for _, name := range []string{"a", "b", "c"} {
				appendContinueDirent(t, buf, name, uint32(os.ModeDir))
			}
			if err := p.parseFrame(buf.Done()); err != nil {
				t.Fatal(err)
			}
			for _, marker := range tc.markers {
				if err := p.parseFrame([]byte{marker}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.final != wsfsprotocol.ErrorOK {
				appendContinueDirent(t, buf, "partial", 0o644)
				if err := p.parseFrame(buf.Done()); err != nil {
					t.Fatal(err)
				}
			}
			p.finish(tc.final)
			result := <-root
			if result.code != wsfsprotocol.ErrorOK || len(result.list) != 3 {
				t.Fatalf("root: %+v", result)
			}
			for i, want := range tc.empty {
				item := &result.list[i]
				waitPrefetch(t, item)
				if (item.Child != nil) != want || len(item.Child) != 0 {
					t.Errorf("%s: children %#v, want cached empty = %v", item.Name, item.Child, want)
				}
			}
		})
	}
}
