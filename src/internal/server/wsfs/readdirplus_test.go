package wsfs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"
)

func TestAppendPrefetchTargetUsesSerializedMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	var directory, file os.DirEntry
	for _, entry := range entries {
		switch entry.Name() {
		case "directory":
			directory = entry
		case "file":
			file = entry
		}
	}
	if directory == nil || file == nil {
		t.Fatal("missing test directory entries")
	}
	if !directory.IsDir() || file.IsDir() {
		t.Fatal("unexpected test directory entry types")
	}

	// The directory was downgraded while serializing ROOT, so it must not
	// receive a prefetch section even though the source DirEntry is a directory.
	targets := appendPrefetchTarget(nil, directory, wsfsprotocol.Dirent{})
	if len(targets) != 0 {
		t.Fatalf("got %d targets after downgraded directory, want 0", len(targets))
	}

	// Conversely, a ROOT entry presented as a directory must be selected even
	// when the source DirEntry itself is not marked as one.
	targets = appendPrefetchTarget(nil, file, wsfsprotocol.Dirent{FI: wsfsprotocol.FileInfo{Mode: uint32(os.ModeDir)}})
	if len(targets) != 1 || targets[0].Name() != "file" {
		t.Fatalf("got targets %#v, want file", targets)
	}
}

func TestReadDirPlusOversizedSubdir(t *testing.T) {
	s, conn := newConnectedTestSession(t)
	bigDir := filepath.Join(s.storage.Path, "big")
	if err := os.Mkdir(bigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range maxPrefetchDirEntries + 1 {
		if err := os.WriteFile(filepath.Join(bigDir, fmt.Sprintf("f%04d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Read concurrently so a large response cannot fill the socket before the first read.
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.cmdReadDirPlus(7, wsfsprotocol.CmdReadDirPlusStruct{Path: "/"})
	}()

	var markers []byte
	for {
		code, payload := readTestResponse(t, conn, 7)
		r := bytes.NewReader(payload)
		for r.Len() > 0 {
			marker, _ := r.ReadByte()
			markers = append(markers, marker)
			if marker == wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE {
				var d wsfsprotocol.Dirent
				if err := wsfsprotocol.ReadDirentFromReader(&d, r); err != nil {
					t.Fatal(err)
				}
			}
		}
		if code == wsfsprotocol.ErrorOK {
			break
		}
		if code != wsfsprotocol.ErrorPartialResponse {
			t.Fatalf("unexpected response code %d", code)
		}
	}
	waitDone(t, done, time.Second, "ReadDirPlus response")
	const entry = wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE
	want := []byte{entry, wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH}
	want = append(want, bytes.Repeat([]byte{entry}, maxPrefetchDirEntries)...)
	want = append(want, wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT)
	if !bytes.Equal(markers, want) {
		t.Fatalf("unexpected record sequence (%d records): %x", len(markers), markers)
	}
}

func TestReadDirPlusRejectsOversizedRecordAtomically(t *testing.T) {
	w := readDirPlusWriter{buf: util.NewBuffer(MaxMsgSize)}
	w.buf.Write([]byte{7, wsfsprotocol.ErrorPartialResponse})
	if err := w.dirent(wsfsprotocol.Dirent{Name: strings.Repeat("x", MaxMsgSize)}); err == nil {
		t.Fatal("accepted oversized dirent")
	}
	w.indicator(wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT)
	if !bytes.Equal(w.buf.Done(), []byte{7, wsfsprotocol.ErrorPartialResponse, wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT}) {
		t.Fatal("partial dirent leaked into response")
	}
}

func TestReadDirPlusContinuesAfterOpenFailures(t *testing.T) {
	s, conn := newConnectedTestSession(t)
	base := s.storage.Path + "/"
	if err := os.WriteFile(base+"child", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	const mark = 9
	const start = wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH
	const abort = wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT
	w := readDirPlusWriter{s: s, mark: mark, buf: util.NewBuffer(MaxMsgSize)}
	w.buf.Write([]byte{mark, wsfsprotocol.ErrorPartialResponse})
	w.prefetch(base + "missing-a/")
	w.prefetch(base + "missing-b/")
	w.prefetch(base)
	for i, want := range [][]byte{{start}, {abort, start}, {abort, start}} {
		code, payload := readTestResponse(t, conn, mark)
		if code != wsfsprotocol.ErrorPartialResponse || !bytes.Equal(payload, want) {
			t.Fatalf("frame %d: code %d, payload %x, want partial %x", i, code, payload, want)
		}
	}
	r := bytes.NewReader(w.buf.Done()[2:])
	if marker, err := r.ReadByte(); err != nil || marker != wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE {
		t.Fatal("missing child record")
	}
	var d wsfsprotocol.Dirent
	if err := wsfsprotocol.ReadDirentFromReader(&d, r); err != nil || d.Name != "child" || r.Len() != 0 {
		t.Fatalf("unexpected child record: name %q, remaining %d, err %v", d.Name, r.Len(), err)
	}
}
