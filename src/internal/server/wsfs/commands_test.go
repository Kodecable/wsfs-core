package wsfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/wsfs/timeval"
	"wsfs-core/internal/share/wsfsprotocol"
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

func TestOutsideSymlinkSharingStoragePrefixIsFlattened(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	siblingDir := dataDir + "2" // shares the string prefix with dataDir
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("outside storage")
	if err := os.WriteFile(filepath.Join(siblingDir, "secret"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(siblingDir, "secret"), filepath.Join(dataDir, "link")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	st, err := storage.NewStorage(&config.Storage{Path: dataDir})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	s := &session{storage: st}

	fi, times, err := timeval.Stat(filepath.Join(dataDir, "link"), false)
	if err != nil {
		t.Fatalf("stat symlink: %v", err)
	}
	fi, _, err = s.restrictingSymlinkByFileInfo(dataDir+"/", fi, times)
	if err != nil {
		t.Fatalf("restrict symlink: %v", err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		t.Fatal("outside symlink sharing the storage prefix was served as a symlink")
	}
	if !fi.Mode().IsRegular() || fi.Size() != int64(len(content)) {
		t.Fatalf("flattened info = %v size %d, want regular file of size %d", fi.Mode(), fi.Size(), len(content))
	}
}

func TestInsideSymlinkIsServedAsSymlink(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "target"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"absolute": filepath.Join(dataDir, "target"),
		"relative": "target",
	} {
		if err := os.Symlink(target, filepath.Join(dataDir, name)); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
	}

	st, err := storage.NewStorage(&config.Storage{Path: dataDir})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	s := &session{storage: st}

	for _, name := range []string{"absolute", "relative"} {
		entryFi, entryTimes, err := timeval.Stat(filepath.Join(dataDir, name), false)
		if err != nil {
			t.Fatalf("stat %s symlink: %v", name, err)
		}
		fi, _, err := s.restrictingSymlinkByFileInfo(dataDir+"/", entryFi, entryTimes)
		if err != nil {
			t.Fatalf("restrict %s symlink: %v", name, err)
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			t.Fatalf("inside %s symlink was not served as a symlink (mode %v)", name, fi.Mode())
		}
	}
}

func TestReadlinkTarget(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("targets are resolved as POSIX absolute paths")
	}
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := storage.NewStorage(&config.Storage{Path: dataDir})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	s := &session{storage: st}
	link := filepath.Join(dataDir, "link")

	tests := []struct {
		name   string
		apath  string
		target string
		want   string
		code   uint8
	}{
		{"absolute inside", link, filepath.Join(dataDir, "file"), "/file", wsfsprotocol.ErrorOK},
		{"relative inside", filepath.Join(dataDir, "sub", "link"), "../file", "/file", wsfsprotocol.ErrorOK},
		{"storage root", link, st.Path, "", wsfsprotocol.ErrorInvalid},
		{"sibling sharing prefix", link, dataDir + "2/secret", "", wsfsprotocol.ErrorType},
		{"parent", link, filepath.Dir(dataDir), "", wsfsprotocol.ErrorType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, code := s.readlinkTarget(tt.apath, tt.target)
			if code != tt.code {
				t.Fatalf("code = %d, want %d", code, tt.code)
			}
			if got != tt.want {
				t.Fatalf("target = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadlinkTargetThroughSymlinkedDirectory(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("targets are resolved as POSIX absolute paths")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "A"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "C"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "E"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// B links to /C, and D inside C links to ../E: seen as /A/B/D the lexical
	// target would be /A/E, but the file is /E.
	if err := os.Symlink(filepath.Join(root, "C"), filepath.Join(root, "A", "B")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := os.Symlink("../E", filepath.Join(root, "C", "D")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	st, err := storage.NewStorage(&config.Storage{Path: root})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	s := &session{storage: st}

	apath := filepath.Join(root, "A", "B", "D")
	raw, err := os.Readlink(apath)
	if err != nil {
		t.Fatal(err)
	}
	target, code := s.readlinkTarget(apath, raw)
	if code != wsfsprotocol.ErrorOK {
		t.Fatalf("code = %d, want %d", code, wsfsprotocol.ErrorOK)
	}
	if target != "/E" {
		t.Fatalf("target = %q, want %q", target, "/E")
	}
}

func TestWriteStreamDataAfterEnd(t *testing.T) {
	s := &session{fastBuffers: make(chan []byte, 1)}
	const mark = 1
	stream := &writeStream{session: s, clientMark: mark, input: make(chan writeStreamInput, 2)}
	s.writeStreams.Store(uint8(mark), stream)
	s.cmdWriteStreamData(mark, wsfsprotocol.CmdWriteStreamDataStruct{IsEnd: 1}, nil)
	s.cmdWriteStreamData(mark, wsfsprotocol.CmdWriteStreamDataStruct{}, make([]byte, 1))
	if len(stream.input) != 1 || len(s.fastBuffers) != 1 {
		t.Fatal("data after end must be rejected and its buffer returned")
	}
	if current, _ := s.loadWriteStream(mark); current != stream {
		t.Fatal("mark released before close response")
	}
	var fd sfd_t
	stream.run(fd, 0)
	if _, ok := s.loadWriteStream(mark); ok {
		t.Fatal("mark retained after stream exit")
	}
}
