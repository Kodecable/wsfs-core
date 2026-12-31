package wsfs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"wsfs-core/internal/server/wsfs/timeval"
	"wsfs-core/internal/server/wsfs/xattr"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/rs/zerolog/log"
)

//go:generate go run genCommandCalls.go -- "../../share/wsfsprotocol/const.go" "commandCalls.go" "wsfs"

const (
	MaxMsgSize                     = wsfsprotocol.MaxMsgSize
	maxReadPayLoad          uint64 = uint64(MaxMsgSize) - 2
	maxXAttrResponsePayload        = wsfsprotocol.MaxResponseLength - 2
)

var (
	errInvalidXAttrList = errors.New("invalid xattr list")
	bufPool             = sync.Pool{
		New: func() any {
			return &util.Buffer{Bytes: alignedBuffer(MaxMsgSize, 2)}
		},
	}
)

func putBuf(buf *util.Buffer) {
	buf.Reset()
	bufPool.Put(buf)
}

// isSymlinkTargetValid reports whether a symlink target is acceptable. An
// absolute target names a path below the storage root; a relative target is
// resolved against the directory that holds the link and must not contain ".."
// components, so it can never leave the storage.
func isSymlinkTargetValid(v string) bool {
	if strings.HasPrefix(v, "/") {
		return util.IsAbsPathValid(v)
	}
	return util.IsRelPathValid(v)
}

func (s *session) dispatchCommand(r io.Reader) (err error) {
	var header [2]byte
	_, err = io.ReadFull(r, header[:])
	if err != nil {
		return fmt.Errorf("bad command header: %w", err)
	}
	//log.Debug().Uint8("Cm", header[0]).Uint8("Op", header[1]).Msg("Recived commnad")
	s.doCommandCall(header[0], header[1], r)
	// coder/websocket requires the current message reader to be drained to EOF
	// before Reader can be called for the next message.
	n, err := io.Copy(io.Discard, r)
	if err != nil {
		return fmt.Errorf("bad command payload: %w", err)
	}
	if n > 0 {
		log.Warn().
			Uint8("Cm", header[0]).
			Uint8("Op", header[1]).
			Int64("TrailingBytes", n).
			Msg("Command payload not fully consumed")
	}
	return nil
}

func osErrCode(err error) uint8 {
	if code, ok := osErrCode_osOverride(err); ok {
		return code
	}
	if os.IsExist(err) {
		return wsfsprotocol.ErrorExists
	} else if os.IsNotExist(err) {
		return wsfsprotocol.ErrorNotExists
	} else if os.IsPermission(err) {
		return wsfsprotocol.ErrorAccessRestricted
	} else {
		return wsfsprotocol.ErrorUnknown
	}
}

func xattrErrorCode(err error) uint8 {
	if xattr.IsNoXAttr(err) {
		return wsfsprotocol.ErrorNoXAttr
	}
	return wsfsErrCode(err)
}

func makeWSFSFileInfo(fi fs.FileInfo, times timeval.Times, owner wsfsprotocol.FileInfoFlags) wsfsprotocol.FileInfo {
	return wsfsprotocol.FileInfo{
		Size:    uint64(fi.Size()),
		Mode:    uint32(fi.Mode()),
		Flags:   owner | times.Flags,
		NLink:   fileNLink(fi),
		InoHash: fileInoHash(fi),
		MTime:   times.MTime,
		ATime:   times.ATime,
		CTime:   times.CTime,
		BTime:   times.BTime,
	}
}

// readlinkTarget resolves a readlink(2) result of the link at apath to an
// absolute host path and converts it into a target relative to the storage
// root. It reports ErrorInvalid for a link that names the storage root itself
// and ErrorType for a target outside the storage.
func (s *session) readlinkTarget(apath, target string) (string, uint8) {
	if target != "" && target[0] != '/' {
		base := filepath.Dir(apath)
		// A relative target belongs to the directory holding the link, and that
		// directory may itself be reached through a symlink, as here:
		//   /
		//   ├─ A
		//   │  └─ B (link to /C)
		//   ├─ C
		//   │  └─ D (link to ../E)
		//   └─ E
		// D is requested as /A/B/D. Lexically, ../E gives /A/E, which does not
		// exist; the link really lives in C, so its target is /E. Resolve the
		// real directory first, and fall back to the client's path when that
		// leaves the storage, which also covers a storage root behind a symlink.
		if realBase, err := filepath.EvalSymlinks(base); err == nil && s.storage.Contains(realBase) {
			base = realBase
		}
		target = filepath.Join(base, target)
	}
	target = filepath.Clean(target)
	// A link to the storage root itself has no target a client could follow:
	// trimming the root would leave an empty path.
	if target == s.storage.Path {
		return "", wsfsprotocol.ErrorInvalid
	}
	if !s.storage.Contains(target) {
		return "", wsfsprotocol.ErrorType
	}
	return strings.TrimPrefix(target, s.storage.Path), wsfsprotocol.ErrorOK
}

// writeReadlinkError reports why a link target cannot be served.
func (s *session) writeReadlinkError(clientMark uint8, code uint8) {
	desc := "syscall error"
	if code == wsfsprotocol.ErrorInvalid {
		desc = "link to the storage root"
	}
	s.writeRspError(clientMark, code, desc)
}

// base ends with "/"
func (s *session) restrictingSymlinkByFileInfo(base string, fi fs.FileInfo, times timeval.Times) (fs.FileInfo, timeval.Times, error) {
	target, err := os.Readlink(base + fi.Name())
	if err != nil {
		return fi, timeval.Times{}, err
	}

	if target[0] != '/' {
		target = base + target
	}
	target = path.Clean(target)

	if s.storage.Contains(target) {
		return fi, times, nil
	} else {
		// We stat(base + fi.Name()) here rather stat(target)
		// Consider this situation:
		//   /
		//   ├─ A
		//   │  └─ B (link to /C)
		//   ├─ C
		//   │  └─ D (link to ../E)
		//   └─ E
		// If base is B and fi is D, var target will point to /A/B/E which not exists,
		// but this file is actually /E which do exists.
		return timeval.Stat(base+fi.Name(), true)
	}
}

func ensureDirBase(path string) string {
	if strings.HasSuffix(path, "/") {
		return path
	}
	return path + "/"
}

func (s *session) lookupDirent(dirBase string, dirent fs.DirEntry) (wdirent wsfsprotocol.Dirent, err error) {
	wdirent.Name = dirent.Name()
	entryPath := dirBase + dirent.Name()
	fi, times, err := timeval.Stat(entryPath, false)
	if err != nil {
		return
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		fi, times, err = s.restrictingSymlinkByFileInfo(dirBase, fi, times)
		if err != nil {
			return
		}
	}
	wdirent.FI = makeWSFSFileInfo(fi, times, s.convOwner(fi))
	return
}

func (s *session) getAttr(apath string) (fs.FileInfo, timeval.Times, error) {
	fi, times, err := timeval.Stat(apath, false)
	if err != nil {
		return nil, timeval.Times{}, err
	}
	if fi.Mode()&fs.ModeSymlink == 0 {
		return fi, times, nil
	}
	return s.restrictingSymlinkByFileInfo(filepath.Dir(apath)+"/", fi, times)
}

func (s *session) cmdReadDir(clientMark uint8, req wsfsprotocol.CmdReadDirStruct) {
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
	defer func() {
		if f.Close() != nil {
			log.Error().Err(err).Str("Path", apath).Msg("close dir failed")
		}
	}()

	rsp := bufPool.Get().(*util.Buffer)
	defer putBuf(rsp)
	rsp.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
	for {
		dirents, readdirerr := f.ReadDir(16)
		if readdirerr != nil && !errors.Is(readdirerr, io.EOF) {
			s.writeRspError(clientMark, wsfsErrCode(readdirerr), "read dir failed")
			break
		}

		for _, dirent := range dirents {
			wdirent, lookupErr := s.lookupDirent(dirBase, dirent)
			if lookupErr != nil {
				wdirent = wsfsprotocol.Dirent{
					Name: dirent.Name(),
					FI: wsfsprotocol.FileInfo{
						Mode:  uint32(os.ModeIrregular),
						Flags: wsfsprotocol.OWNER_NN,
						NLink: 1,
					},
				}
			}

			if rsp.Written()+wsfsprotocol.GetDirentRequiredSize(wdirent) > wsfsprotocol.MaxMsgSize {
				s.write(rsp.Done())
				rsp.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
			}
			if err := wdirent.WriteToBuffer(rsp); err != nil {
				s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "encode directory entry failed")
				return
			}
		}

		if len(dirents) == 0 || errors.Is(readdirerr, io.EOF) {
			rsp.Bytes[1] = wsfsprotocol.ErrorOK
			s.write(rsp.Done())
			break
		}
	}
}

func (s *session) cmdGetAttr(clientMark uint8, req wsfsprotocol.CmdGetAttrStruct) {
	lpath := req.Path

	if !util.IsAbsPathValid(lpath) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad path")
		return
	}
	apath := s.storage.Path + lpath

	fi, times, err := s.getAttr(apath)
	if err != nil {
		goto BAD
	}
	if s.beginRsp(clientMark, wsfsprotocol.ErrorOK) {
		err = wsfsprotocol.RspGetAttr{
			FI: makeWSFSFileInfo(fi, times, s.convOwner(fi)),
		}.WriteAsWSMsg(
			s.writer, &s.writeBuf)
		s.writeDone(err)
	}
	return
BAD:
	s.writeRspError(clientMark, wsfsErrCode(err), "syscall error")
}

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

func (s *session) writeDirentChunk(rsp *util.Buffer, clientMark uint8, wdirent wsfsprotocol.Dirent) error {
	requiredSize := 1 + wsfsprotocol.GetDirentRequiredSize(wdirent)
	if rsp.Written()+requiredSize > MaxMsgSize {
		s.write(rsp.Done())
		rsp.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
	}
	rsp.Write([]byte{wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE})
	return wdirent.WriteToBuffer(rsp)
}

func (s *session) writePrefetchIndicator(rsp *util.Buffer, clientMark uint8, indicator uint8) {
	requiredSize := 1
	if rsp.Written()+requiredSize > MaxMsgSize {
		s.write(rsp.Done())
		rsp.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
	}
	rsp.Write([]byte{indicator})
}

type prefetchDirState struct {
	absPath string
	file    *os.File
	pending []fs.DirEntry
	count   int
}

func (s *session) preparePrefetchDir(dirBase string, entry fs.DirEntry) (*prefetchDirState, error) {
	childAbsPath := dirBase + entry.Name() + "/"
	cf, err := os.Open(childAbsPath)
	if err != nil {
		return nil, err
	}

	entries, readErr := cf.ReadDir(16)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		cf.Close()
		return nil, readErr
	}
	return &prefetchDirState{
		absPath: childAbsPath,
		file:    cf,
		pending: entries,
		count:   0,
	}, nil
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

func (s *session) streamPrefetchDir(rsp *util.Buffer, clientMark uint8, state *prefetchDirState) (failed bool, err error) {
	defer state.file.Close()

	for {
		for _, entry := range state.pending {
			state.count++
			if state.count > maxPrefetchDirEntries {
				return true, nil
			}
			if err := s.writeDirentChunk(rsp, clientMark, s.lookupDirentSafe(state.absPath, entry)); err != nil {
				return false, err
			}
		}

		entries, err := state.file.ReadDir(16)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return false, nil
			}
			return true, nil
		}
		state.pending = entries
	}
}

const (
	maxRootEntriesForPrefetch = 500
	maxPrefetchDirEntries     = 1000
	maxPrefetchDirs           = 32
)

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

	// 探测根目录是否超出 prefetch 门槛；ROOT 结果始终完整返回。
	first, err := f.ReadDir(maxRootEntriesForPrefetch + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		s.writeRspError(clientMark, wsfsErrCode(err), "read dir failed")
		return
	}
	disablePrefetch := len(first) > maxRootEntriesForPrefetch

	// 发送第一批 ROOT 条目
	rsp := bufPool.Get().(*util.Buffer)
	rsp.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
	prefetchTargets := make([]fs.DirEntry, 0, len(first))
	for _, entry := range first {
		dirent := s.lookupDirentSafe(dirBase, entry)
		if err := s.writeDirentChunk(rsp, clientMark, dirent); err != nil {
			putBuf(rsp)
			s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "encode directory entry failed")
			return
		}
		if !disablePrefetch {
			prefetchTargets = appendPrefetchTarget(prefetchTargets, entry, dirent)
		}
	}

	// 继续读剩余 ROOT 条目
	for {
		more, err := f.ReadDir(16)
		for _, entry := range more {
			if err := s.writeDirentChunk(rsp, clientMark, s.lookupDirentSafe(dirBase, entry)); err != nil {
				putBuf(rsp)
				s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "encode directory entry failed")
				return
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			putBuf(rsp)
			s.writeRspError(clientMark, wsfsErrCode(err), "read dir failed")
			return
		}
		if errors.Is(err, io.EOF) || len(more) == 0 {
			break
		}
	}

	// 结束 ROOT 段
	if disablePrefetch {
		rsp.Bytes[1] = wsfsprotocol.ErrorOK
		s.write(rsp.Done())
		putBuf(rsp)
		return
	}
	s.write(rsp.Done())
	putBuf(rsp)

	// Prefetch child directories.
	//
	// Response framing semantics:
	// - ROOT entries are streamed first as CONTINUE records.
	// - PREFETCH starts a new child-directory prefetch section for the next
	//   directory entry from the ROOT result, in ROOT order.
	// - PREFETCH_SKIP means the current prefetch section is invalid and must be
	//   discarded; the next prefetch section starts immediately for the next
	//   directory entry from the ROOT result, again in ROOT order.
	// - PREFETCH and PREFETCH_SKIP are pure section markers. They do not carry a
	//   directory name or an implicit first dirent.
	// - An empty directory is represented naturally: PREFETCH begins its section,
	//   then the next indicator arrives without any CONTINUE records in between.
	prefetchCount := 0
	for targetIdx := 0; targetIdx < len(prefetchTargets) && prefetchCount < maxPrefetchDirs; {
		state, err := s.preparePrefetchDir(dirBase, prefetchTargets[targetIdx])
		prefetchCount++
		if err != nil {
			s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "read prefetch dir failed")
			return
		}

		rsp := bufPool.Get().(*util.Buffer)
		rsp.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
		s.writePrefetchIndicator(rsp, clientMark, wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH)

		for {
			failed, streamErr := s.streamPrefetchDir(rsp, clientMark, state)
			if streamErr != nil {
				putBuf(rsp)
				s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "encode directory entry failed")
				return
			}
			if !failed {
				s.write(rsp.Done())
				putBuf(rsp)
				targetIdx++
				break
			}

			targetIdx++
			if targetIdx >= len(prefetchTargets) || prefetchCount >= maxPrefetchDirs {
				putBuf(rsp)
				s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "read prefetch dir failed")
				return
			}

			nextState, err := s.preparePrefetchDir(dirBase, prefetchTargets[targetIdx])
			prefetchCount++
			if err != nil {
				putBuf(rsp)
				s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "read prefetch dir failed")
				return
			}

			s.writePrefetchIndicator(rsp, clientMark, wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_SKIP)
			state = nextState
		}
	}

	// 最终 ErrorOK
	s.writeRspOK(clientMark)
}

func (s *session) cmdWriteStreamOpen(clientMark uint8, req wsfsprotocol.CmdWriteStreamOpenStruct, dataBuf []byte) {
	rsfd, ok := s.loadFD(req.FD)
	if !ok {
		if dataBuf != nil {
			s.releaseFastBuffer(dataBuf)
		}
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalidFD, "bad fd")
		return
	}

	stream := &writeStream{
		session:    s,
		clientMark: clientMark,
		input:      make(chan writeStreamInput, writeStreamInputBuffer),
	}
	if _, loaded := s.writeStreams.LoadOrStore(clientMark, stream); loaded {
		if dataBuf != nil {
			s.releaseFastBuffer(dataBuf)
		}
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "write stream already open")
		return
	}

	s.cmdGroup.Go(func() error {
		stream.run(rsfd.fd, req.Offset)
		return nil
	})

	stream.enqueue(writeStreamInput{
		data:    req.Data,
		dataBuf: dataBuf,
	})
}

func (s *session) cmdWriteStreamData(clientMark uint8, req wsfsprotocol.CmdWriteStreamDataStruct, dataBuf []byte) {
	stream, ok := s.loadWriteStream(clientMark)
	if !ok || stream.ended {
		if dataBuf != nil {
			s.releaseFastBuffer(dataBuf)
		}
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "write stream not open")
		return
	}

	stream.enqueue(writeStreamInput{
		data:    req.Data,
		dataBuf: dataBuf,
		isEnd:   req.IsEnd != 0,
	})
}

func (s *session) writeRspWriteStreamClose(clientMark uint8, written uint64) {
	if !s.beginRsp(clientMark, wsfsprotocol.ErrorOK) {
		return
	}
	err := wsfsprotocol.RspWriteStreamClose{Written: written}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
}

func (s *session) cmdSetXAttr(clientMark uint8, req wsfsprotocol.CmdSetXAttrStruct) {
	if !util.IsAbsPathValid(req.Path) {
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalid, "bad path")
		return
	}
	if req.Key == "" || strings.IndexByte(req.Key, 0) >= 0 {
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalid, "bad xattr key")
		return
	}
	if !s.isXAttrKeyAllowed(req.Key) {
		s.reliableError(clientMark, wsfsprotocol.ErrorStateBlocked, "xattr key is not allowed")
		return
	}
	path := s.storage.Path + req.Path

	if err := xattr.Set(path, req.Key, req.Value, req.Flag); err != nil {
		s.reliableError(clientMark, xattrErrorCode(err), "xattr syscall error")
		return
	}
	s.reliableResult(clientMark, wsfsprotocol.ErrorOK, nil)
}

func (s *session) cmdGetXAttr(clientMark uint8, req wsfsprotocol.CmdGetXAttrStruct) {
	if !util.IsAbsPathValid(req.Path) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad path")
		return
	}
	if req.Key == "" || strings.IndexByte(req.Key, 0) >= 0 {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad xattr key")
		return
	}
	if !s.isXAttrKeyAllowed(req.Key) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorStateBlocked, "xattr key is not allowed")
		return
	}
	path := s.storage.Path + req.Path

	data, err := xattr.Get(path, req.Key, req.Mode)

	if err != nil {
		s.writeRspError(clientMark, xattrErrorCode(err), "xattr syscall error")
		return
	}
	s.writeXAttrData(clientMark, data)
}

func (s *session) cmdListXAttr(clientMark uint8, req wsfsprotocol.CmdListXAttrStruct) {
	if !util.IsAbsPathValid(req.Path) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad path")
		return
	}
	path := s.storage.Path + req.Path

	data, err := xattr.List(path, req.Mode)
	if err != nil {
		s.writeRspError(clientMark, xattrErrorCode(err), "xattr syscall error")
		return
	}
	data, err = s.filterXAttrList(data)

	if err != nil {
		s.writeRspError(clientMark, wsfsprotocol.ErrorIO, "bad xattr list")
		return
	}
	s.writeXAttrData(clientMark, data)
}

func (s *session) cmdRemoveXAttr(clientMark uint8, req wsfsprotocol.CmdRemoveXAttrStruct) {
	if !util.IsAbsPathValid(req.Path) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad path")
		return
	}
	if req.Key == "" || strings.IndexByte(req.Key, 0) >= 0 {
		s.writeRspError(clientMark, wsfsprotocol.ErrorInvalid, "bad xattr key")
		return
	}
	if !s.isXAttrKeyAllowed(req.Key) {
		s.writeRspError(clientMark, wsfsprotocol.ErrorStateBlocked, "xattr key is not allowed")
		return
	}

	path := s.storage.Path + req.Path

	if err := xattr.Remove(path, req.Key, req.Mode); err != nil {
		s.writeRspError(clientMark, xattrErrorCode(err), "xattr syscall error")
		return
	}
	s.writeRspOK(clientMark)
}

func (s *session) isXAttrKeyAllowed(key string) bool {
	for _, prefix := range s.featureOpts.AllowedXAttrPrefix {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func (s *session) filterXAttrList(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return data, nil
	}
	if data[len(data)-1] != 0 {
		return nil, errInvalidXAttrList
	}

	filtered := make([]byte, 0, len(data))
	for len(data) > 0 {
		end := bytes.IndexByte(data, 0)
		if end <= 0 {
			return nil, errInvalidXAttrList
		}
		key := string(data[:end])
		for _, prefix := range s.featureOpts.AllowedXAttrPrefix {
			if strings.HasPrefix(key, prefix) {
				filtered = append(filtered, data[:end+1]...)
				break
			}
		}
		data = data[end+1:]
	}
	return filtered, nil
}

func (s *session) writeXAttrData(clientMark uint8, data []byte) {
	if len(data) == 0 {
		s.writeRspOK(clientMark)
		return
	}

	buf := bufPool.Get().(*util.Buffer)
	defer putBuf(buf)
	for len(data) > maxXAttrResponsePayload {
		buf.Write([]byte{clientMark, wsfsprotocol.ErrorPartialResponse})
		buf.Write(data[:maxXAttrResponsePayload])
		s.write(buf.Done())
		data = data[maxXAttrResponsePayload:]
	}
	buf.Write([]byte{clientMark, wsfsprotocol.ErrorOK})
	buf.Write(data)
	s.write(buf.Done())
}
