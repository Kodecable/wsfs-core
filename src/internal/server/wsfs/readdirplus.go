package wsfs

import (
	"errors"
	"io"
	"io/fs"
	"os"

	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"
)

const (
	maxRootEntriesForPrefetch = 500
	maxPrefetchDirEntries     = 1000
	maxPrefetchDirs           = 32
)

var errPrefetchLimit = errors.New("directory exceeds prefetch limit")

func (s *session) lookupDirentSafe(dirBase string, entry fs.DirEntry) wsfsprotocol.Dirent {
	wdirent, err := s.lookupDirent(dirBase, entry)
	if err != nil {
		return wsfsprotocol.Dirent{
			Name: entry.Name(),
			FI: wsfsprotocol.FileInfo{
				Mode:  uint32(os.ModeIrregular),
				Flags: wsfsprotocol.OWNER_NN,
				NLink: 1,
			},
		}
	}
	return wdirent
}

// appendPrefetchTarget keeps the prefetch sequence identical to the ROOT
// sequence visible to the client.  fs.DirEntry.IsDir may disagree with the
// serialized mode when metadata lookup fails or a symlink is resolved.
func appendPrefetchTarget(targets []fs.DirEntry, entry fs.DirEntry, dirent wsfsprotocol.Dirent) []fs.DirEntry {
	if dirent.FI.Mode&uint32(os.ModeDir) == 0 {
		return targets
	}
	return append(targets, entry)
}

// A record must fit entirely in one frame. Flush at section starts as well
// so the client can use ROOT and completed sections before the next read.
type readDirPlusWriter struct {
	s    *session
	mark uint8
	buf  *util.Buffer
}

func (w *readDirPlusWriter) flush() {
	w.s.write(w.buf.Done())
	w.buf.Write([]byte{w.mark, wsfsprotocol.ErrorPartialResponse})
}

func (w *readDirPlusWriter) indicator(marker uint8) {
	if w.buf.Written() == MaxMsgSize {
		w.flush()
	}
	w.buf.Write([]byte{marker})
}

func (w *readDirPlusWriter) dirent(d wsfsprotocol.Dirent) error {
	size := 1 + wsfsprotocol.GetDirentRequiredSize(d)
	if size > MaxMsgSize-2 {
		return io.ErrShortBuffer
	}
	if w.buf.Written()+size > MaxMsgSize {
		w.flush()
	}
	// Advance past the indicator only once the entire entry is encoded.
	record := util.Buffer{Bytes: w.buf.Bytes[w.buf.Written():]}
	record.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE})
	if err := d.WriteToBuffer(&record); err != nil {
		return err
	}
	w.buf.Grow(record.Written())
	return nil
}

func (w *readDirPlusWriter) prefetch(base string) {
	w.indicator(wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH)
	w.flush()
	if err := w.streamPrefetchDir(base); err != nil {
		w.indicator(wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT)
	}
}

func (w *readDirPlusWriter) streamPrefetchDir(base string) error {
	f, err := os.Open(base)
	if err != nil {
		return err
	}
	defer f.Close()

	count := 0
	for {
		entries, err := f.ReadDir(16)
		for _, entry := range entries {
			count++
			if count > maxPrefetchDirEntries {
				return errPrefetchLimit
			}
			if err := w.dirent(w.s.lookupDirentSafe(base, entry)); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (s *session) cmdReadDirPlus(clientMark uint8, req wsfsprotocol.CmdReadDirPlusStruct) {
	path := req.Path

	if !util.IsAbsPathValid(path) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad path")
		return
	}
	apath := s.storage.Path + path
	dirBase := ensureDirBase(apath)

	f, err := os.Open(apath)
	if err != nil {
		s.writeRspError(clientMark, wsfsErrCode(err), "open dir failed")
		return
	}
	defer f.Close()

	buf := bufPool.Get().(*util.Buffer)
	defer putBuf(buf)
	buf.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
	w := readDirPlusWriter{s: s, mark: clientMark, buf: buf}

	// Probe once for the prefetch threshold, then stream any remaining ROOT entries.
	var targets []fs.DirEntry
	entries, err := f.ReadDir(maxRootEntriesForPrefetch + 1)
	prefetch := len(entries) <= maxRootEntriesForPrefetch
	for {
		if err != nil && !errors.Is(err, io.EOF) {
			s.writeRspError(clientMark, wsfsErrCode(err), "read dir failed")
			return
		}
		for _, entry := range entries {
			d := s.lookupDirentSafe(dirBase, entry)
			if err := w.dirent(d); err != nil {
				s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "encode directory entry failed")
				return
			}
			if prefetch && len(targets) < maxPrefetchDirs {
				targets = appendPrefetchTarget(targets, entry, d)
			}
		}
		if len(entries) == 0 || errors.Is(err, io.EOF) {
			break
		}
		entries, err = f.ReadDir(16)
	}

	for _, entry := range targets {
		w.prefetch(dirBase + entry.Name() + "/")
	}
	buf.Bytes[1] = wsfsprotocol.ErrorOK
	s.write(buf.Done())
}
