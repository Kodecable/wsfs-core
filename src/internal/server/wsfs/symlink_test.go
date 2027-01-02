package wsfs

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

func TestIsSymlinkTargetValid(t *testing.T) {
	valid := []string{
		"/",
		"/a",
		"/a/b",
		"/a/",
		"a",
		"a/b",
		"a/",
	}
	for _, target := range valid {
		if !isSymlinkTargetValid(target) {
			t.Errorf("target %q rejected", target)
		}
	}

	invalid := []string{
		"",
		"//",
		"/a//b",
		"a//b",
		".",
		"..",
		"./a",
		"../a",
		"a/./b",
		"a/../b",
		"/a/./b",
		"/a/../b",
		"/a/..",
	}
	for _, target := range invalid {
		if isSymlinkTargetValid(target) {
			t.Errorf("target %q accepted", target)
		}
	}
}

func TestReadLinkLongTarget(t *testing.T) {
	s, conn := newConnectedTestSession(t)
	raw := strings.Repeat("a/", 150) + "leaf"
	if err := os.Symlink(raw, filepath.Join(s.storage.Path, "longlink")); err != nil {
		t.Fatal(err)
	}
	s.cmdReadLink(3, wsfsprotocol.CmdReadLinkStruct{Path: "/longlink"})
	code, payload := readTestResponse(t, conn, 3)
	if code != wsfsprotocol.ErrorOK {
		t.Fatalf("got code %d, want ErrorOK", code)
	}
	var rsp wsfsprotocol.RspReadLink
	if err := wsfsprotocol.ReadRspReadLinkFromReader(&rsp, bytes.NewReader(payload)); err != nil {
		t.Fatal(err)
	}
	if want := filepath.FromSlash("/" + raw); rsp.TargetPath != want {
		t.Fatalf("got %q, want %q", rsp.TargetPath, want)
	}
}

func TestReadlinkTargetFrameLimit(t *testing.T) {
	s := newTestSession(t)
	// The host path exceeds the wire limit even when the returned path fits.
	target := string(filepath.Separator) + strings.Repeat("a", wsfsprotocol.MaxReadlinkTargetLength-1)
	got, code := s.readlinkTarget(filepath.Join(s.storage.Path, "link"), target[1:])
	if code != wsfsprotocol.ErrorOK || got != target {
		t.Fatalf("exact limit: code %d, length %d", code, len(got))
	}
	if _, code := s.readlinkTarget(filepath.Join(s.storage.Path, "link"), target[1:]+"x"); code != wsfsprotocol.ErrorTooLong {
		t.Fatalf("over limit: got code %d", code)
	}
}
