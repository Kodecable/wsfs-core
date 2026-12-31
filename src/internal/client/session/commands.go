package session

import (
	"bytes"
	"os"
	"strings"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/rs/zerolog/log"
)

type DirItem struct {
	Name  string
	FI    wsfsprotocol.FileInfo
	Child []DirItem
	Data  []byte

	// childReady is non-nil iff this entry has an asynchronous CmdReadDirPlus
	// prefetch result pending. Readers block on this channel before using
	// Child; the background goroutine closes it once the final Child state is
	// known.
	//
	// Child semantics after childReady is closed:
	//   nil             - no cached result, fall back to network
	//   []DirItem{}     - cached empty directory result
	//   []DirItem{...}  - cached non-empty directory result
	childReady chan struct{}
}

// WaitPrefetch blocks until the background goroutine has finished resolving
// this entry's prefetched Child state.
func (d *DirItem) WaitPrefetch() {
	if d.childReady != nil {
		<-d.childReady
	}
}

// PrefetchReady returns the channel closed when this entry's pending prefetch
// result is resolved, or nil if there is no pending prefetch.
func (d DirItem) PrefetchReady() <-chan struct{} {
	return d.childReady
}

const directIOAlignment = 4 * 1024

// Only round down intermediate chunks. Never pad the caller's last bytes.
func writeChunkSize(remaining, limit int, direct bool) int {
	if remaining <= limit {
		return remaining
	}
	if direct {
		return limit / directIOAlignment * directIOAlignment
	}
	return limit
}

const maxWritePayload int = maxFrameSize - 6 // header(2) + FD(4)

func appendDirItemsFromReader(list []DirItem, r *bytes.Reader) ([]DirItem, error) {
	for r.Len() > 0 {
		var ent wsfsprotocol.Dirent
		if err := wsfsprotocol.ReadDirentFromReader(&ent, r); err != nil {
			return list, err
		}
		list = append(list, makeDirItemFromDirent(&ent))
	}
	return list, nil
}

func readRspErrorDesc(data []byte) string {
	var rsp wsfsprotocol.RspError
	if err := wsfsprotocol.ReadRspErrorFromReader(&rsp, bytes.NewReader(data)); err != nil {
		log.Error().Err(err).Msg("Failed to decode error response")
		return ""
	}
	return rsp.Desc
}

const (
	sectionRoot     = 0
	sectionPrefetch = 1
)

type readDirPlusResult struct {
	list []DirItem
	code uint8
}

func makeDirItemFromDirent(d *wsfsprotocol.Dirent) DirItem {
	return DirItem{
		Name: d.Name,
		FI:   d.FI,
	}
}

// setChild populates list[idx].Child with a cached directory result and closes
// childReady so waiters can observe the final Child value.
func setChild(list []DirItem, idx int, items []DirItem) {
	if items == nil {
		items = []DirItem{}
	}
	list[idx].Child = items
	if list[idx].childReady != nil {
		close(list[idx].childReady)
	}
}

// closeChildReady closes the childReady channel for the given entry without
// populating Child, leaving Child == nil to mean "no cached result".
func closeChildReady(list []DirItem, idx int) {
	if list[idx].childReady != nil {
		close(list[idx].childReady)
	}
}

// closeAllRemainingChildReady closes every childReady channel that was
// created for directory entries but never explicitly resolved (neither
// via setChild nor via closedChildReady).  This must be called once,
// at the end of the response stream, so that no Lookup goroutine blocks
// indefinitely.
//
// IMPORTANT: The caller (parseReadDirPlus) holds a reference to the
// backing array of list via the same slice header it already sent
// through rootCh.  After rootCh delivery the goroutine only *mutates*
// existing fields (Child, childReady) – it never appends to list, so the
// backing array is shared safely with the receiver.
func closeAllRemainingChildReady(list []DirItem, pendingDirs []int) {
	for _, idx := range pendingDirs {
		closeChildReady(list, idx)
	}
}

// parseReadDirPlus is a two-phase parser:
//
//	Phase 1 — process ROOT-section messages, build list.  As soon as the
//	  parser leaves the ROOT section (first PREFETCH indicator or
//	  ErrorOK), it sends list+code through rootCh so that CmdReadDirPlus
//	  can return immediately.
//	Phase 2 — continue processing PREFETCH messages in the background.
//	  For each successfully prefetched directory, Child is populated
//	  and childReady is closed; for skipped or missing directories only
//	  childReady is closed.
func (s *Session) parseReadDirPlus(
	clientMark uint8,
	connDone <-chan struct{},
	rootCh chan<- readDirPlusResult,
) {
	section := sectionRoot
	var list []DirItem
	var items []DirItem
	currentPrefetchIdx := -1
	rootSent := false
	pendingDirs := make([]int, 0)

	defer func() {
		s.releaseClientMark(clientMark)
	}()

	readDirent := func(r *bytes.Reader) (wsfsprotocol.Dirent, bool) {
		var d wsfsprotocol.Dirent
		if err := wsfsprotocol.ReadDirentFromReader(&d, r); err != nil {
			log.Error().Err(err).Msg("Failed to read dirent in ReadDirPlus")
			if currentPrefetchIdx >= 0 {
				closeChildReady(list, currentPrefetchIdx)
			}
			closeAllRemainingChildReady(list, pendingDirs)
			if !rootSent {
				rootCh <- readDirPlusResult{list: nil, code: wsfsprotocol.ErrorIO}
			}
			return wsfsprotocol.Dirent{}, false
		}
		return d, true
	}

	nextPendingDir := func() int {
		if len(pendingDirs) == 0 {
			return -1
		}
		idx := pendingDirs[0]
		pendingDirs = pendingDirs[1:]
		return idx
	}

	flushPrefetch := func(commit bool) {
		if section != sectionPrefetch || currentPrefetchIdx < 0 {
			return
		}
		if commit {
			setChild(list, currentPrefetchIdx, items)
		} else {
			closeChildReady(list, currentPrefetchIdx)
		}
		items = nil
		currentPrefetchIdx = -1
	}

	for {
		rsp, waitErr := s.waitResponse(clientMark, connDone)
		if waitErr != nil {
			flushPrefetch(false)
			closeAllRemainingChildReady(list, pendingDirs)
			if !rootSent {
				rootCh <- readDirPlusResult{list: nil, code: wsfsprotocol.ErrorIO}
			}
			return
		}
		code := rsp.Bytes[1]

		if code != wsfsprotocol.ErrorOK &&
			code != wsfsprotocol.ErrorPartialResponse {
			flushPrefetch(false)
			closeAllRemainingChildReady(list, pendingDirs)
			bufPool.Put(rsp)
			if !rootSent {
				rootCh <- readDirPlusResult{list: nil, code: code}
			}
			return
		}

		r := bytes.NewReader(rsp.Bytes[2:rsp.Written()])

		for r.Len() > 0 {
			indicator, err := r.ReadByte()
			if err != nil {
				log.Error().Err(err).Msg("Failed to read indicator in ReadDirPlus")
				flushPrefetch(false)
				closeAllRemainingChildReady(list, pendingDirs)
				bufPool.Put(rsp)
				if !rootSent {
					rootCh <- readDirPlusResult{list: nil, code: wsfsprotocol.ErrorIO}
				}
				return
			}

			switch indicator {
			case wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE:
				d, ok := readDirent(r)
				if !ok {
					bufPool.Put(rsp)
					return
				}
				di := makeDirItemFromDirent(&d)
				if section == sectionRoot {
					if d.FI.Mode&uint32(os.ModeDir) != 0 {
						di.childReady = make(chan struct{})
						pendingDirs = append(pendingDirs, len(list))
					}
					list = append(list, di)
				} else {
					items = append(items, di)
				}
			case wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH:
				if !rootSent {
					rootCh <- readDirPlusResult{list: list, code: wsfsprotocol.ErrorOK}
					rootSent = true
				}
				flushPrefetch(true)
				section = sectionPrefetch
				currentPrefetchIdx = nextPendingDir()
				if currentPrefetchIdx < 0 {
					log.Error().Msg("ReadDirPlus prefetch ordering mismatch")
					closeAllRemainingChildReady(list, pendingDirs)
					bufPool.Put(rsp)
					if !rootSent {
						rootCh <- readDirPlusResult{list: nil, code: wsfsprotocol.ErrorIO}
					}
					return
				}
			case wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_SKIP:
				if !rootSent {
					rootCh <- readDirPlusResult{list: list, code: wsfsprotocol.ErrorOK}
					rootSent = true
				}
				flushPrefetch(false)
				section = sectionPrefetch
				currentPrefetchIdx = nextPendingDir()
				if currentPrefetchIdx < 0 {
					log.Error().Msg("ReadDirPlus prefetch skip ordering mismatch")
					closeAllRemainingChildReady(list, pendingDirs)
					bufPool.Put(rsp)
					if !rootSent {
						rootCh <- readDirPlusResult{list: nil, code: wsfsprotocol.ErrorIO}
					}
					return
				}
			default:
				log.Error().Uint8("Indicator", indicator).Msg("Unknown ReadDirPlus indicator")
				flushPrefetch(false)
				closeAllRemainingChildReady(list, pendingDirs)
				bufPool.Put(rsp)
				if !rootSent {
					rootCh <- readDirPlusResult{list: nil, code: wsfsprotocol.ErrorIO}
				}
				return
			}
		}
		bufPool.Put(rsp)

		if code == wsfsprotocol.ErrorOK {
			flushPrefetch(true)
			closeAllRemainingChildReady(list, pendingDirs)
			if !rootSent {
				rootCh <- readDirPlusResult{list: list, code: wsfsprotocol.ErrorOK}
			}
			return
		}
	}
}

func (s *Session) CmdReadDirPlus(path string) (list []DirItem, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdReadDirPlus)
	if !ok {
		s.releaseClientMark(clientMark)
		return nil, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdReadDirPlusStruct{Path: path}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return nil, wsfsprotocol.ErrorIO
	}

	rootCh := make(chan readDirPlusResult, 1)
	go func() {
		s.parseReadDirPlus(clientMark, connDone, rootCh)
	}()

	result := <-rootCh
	return result.list, result.code
}

func (s *Session) CmdOpen(path string, oflag uint32, fmode uint32) (uint32, uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return 0, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdOpen)
	if !ok {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdOpenStruct{Path: path, OFlag: oflag, FMode: fmode}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code := rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return 0, code
	}

	var rsp wsfsprotocol.RspOpen
	err = wsfsprotocol.ReadRspOpenFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdOpen response")
		return 0, wsfsprotocol.ErrorIO
	}
	if oflag&wsfsprotocol.O_DIRECT != 0 {
		s.directFDs.Store(rsp.FD, struct{}{})
	}
	return rsp.FD, code
}

func (s *Session) CmdClose(fd uint32) uint8 {
	s.directFDs.Delete(fd)
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdClose)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdCloseStruct{FD: fd}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code := rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return code
}

func (s *Session) CmdRead(fd uint32, dest []byte) (uint64, uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return 0, wsfsprotocol.ErrorIO
	}

	if _, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdRead); !ok {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	slot := s.registerDirectRead(clientMark, dest)
	err := wsfsprotocol.CmdReadStruct{FD: fd, Size: uint64(len(dest))}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		<-slot.done
		putDirectReadSlot(slot)
		return 0, wsfsprotocol.ErrorIO
	}
	<-slot.done
	n, code := uint64(slot.n), slot.code
	failed := slot.err != nil
	putDirectReadSlot(slot)
	if failed {
		return 0, wsfsprotocol.ErrorIO
	}
	return n, code
}

func (s *Session) CmdReadDir(path string) (list []DirItem, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdReadDir)
	if !ok {
		s.releaseClientMark(clientMark)
		return nil, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdReadDirStruct{Path: path}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return nil, wsfsprotocol.ErrorIO
	}

	for {
		rsp, waitErr := s.waitResponse(clientMark, connDone)
		if waitErr != nil {
			s.releaseClientMark(clientMark)
			return nil, wsfsprotocol.ErrorIO
		}
		code = rsp.Bytes[1]

		if code != wsfsprotocol.ErrorOK &&
			code != wsfsprotocol.ErrorPartialResponse {
			bufPool.Put(rsp)
			s.releaseClientMark(clientMark)
			return
		}

		var readErr error
		list, readErr = appendDirItemsFromReader(list, bytes.NewReader(rsp.Bytes[2:rsp.Written()]))
		bufPool.Put(rsp)
		if readErr != nil {
			log.Error().Err(readErr).Msg("Failed to read directory entries")
			s.releaseClientMark(clientMark)
			return nil, wsfsprotocol.ErrorIO
		}

		if code == wsfsprotocol.ErrorPartialResponse {
			continue
		}
		break
	}

	s.releaseClientMark(clientMark)
	return
}

func (s *Session) CmdReadLink(lpath string) (tpath string, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return "", wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdReadLink)
	if !ok {
		s.releaseClientMark(clientMark)
		return "", wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdReadLinkStruct{Path: lpath}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return "", wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return "", wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	var rsp wsfsprotocol.RspReadLink
	err = wsfsprotocol.ReadRspReadLinkFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdReadLink response")
		return "", wsfsprotocol.ErrorIO
	}
	return rsp.TargetPath, code
}

func (s *Session) CmdWrite(fd uint32, data []byte) (written uint64, code uint8) {
	if len(data) <= maxWritePayload {
		return s.writeOnce(fd, data)
	}
	_, direct := s.directFDs.Load(fd)
	for len(data) > 0 {
		size := writeChunkSize(len(data), maxWritePayload, direct)
		n, code := s.writeOnce(fd, data[:size])
		written += n
		if code != wsfsprotocol.ErrorOK || n != uint64(size) {
			return written, code
		}
		data = data[size:]
	}
	return written, wsfsprotocol.ErrorOK
}

func (s *Session) writeOnce(fd uint32, data []byte) (written uint64, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return 0, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdWrite)
	if !ok {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdWriteStruct{FD: fd, Data: data}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	var rsp wsfsprotocol.RspWrite
	err = wsfsprotocol.ReadRspWriteFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdWrite response")
		return 0, wsfsprotocol.ErrorIO
	}
	return rsp.Written, code
}

func (s *Session) CmdSeek(fd uint32, whence uint8, off int64) (pos uint64, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return 0, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdSeek)
	if !ok {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdSeekStruct{FD: fd, Whence: whence, Offset: off}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	var rsp wsfsprotocol.RspSeek
	err = wsfsprotocol.ReadRspSeekFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdSeek response")
		return 0, wsfsprotocol.ErrorIO
	}
	return rsp.Offset, code
}

func (s *Session) CmdAllocate(fd uint32, flag uint32, off uint64, size uint64) uint8 {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdAllocate)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdAllocateStruct{FD: fd, Flag: flag, Offset: off, Size: size}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code := rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return code
}

func (s *Session) CmdGetAttr(fpath string) (fi wsfsprotocol.FileInfo, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return fi, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdGetAttr)
	if !ok {
		s.releaseClientMark(clientMark)
		return fi, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdGetAttrStruct{Path: fpath}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return fi, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.FileInfo{}, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	var rsp wsfsprotocol.RspGetAttr
	err = wsfsprotocol.ReadRspGetAttrFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdGetAttr response")
		return fi, wsfsprotocol.ErrorIO
	}
	return rsp.FI, code
}

func (s *Session) CmdGetAttrByFD(fd uint32) (fi wsfsprotocol.FileInfo, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return fi, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdGetAttrByFD)
	if !ok {
		s.releaseClientMark(clientMark)
		return fi, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdGetAttrByFDStruct{FD: fd}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return fi, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.FileInfo{}, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	var rsp wsfsprotocol.RspGetAttrByFD
	err = wsfsprotocol.ReadRspGetAttrByFDFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdGetAttrByFD response")
		return fi, wsfsprotocol.ErrorIO
	}
	return rsp.FI, code
}

func (s *Session) CmdSetAttr(fpath string, flag uint8, fi wsfsprotocol.FileInfo) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdSetAttr)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdSetAttrStruct{Path: fpath, Flag: flag, FI: fi}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdSync(fd uint32) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdSync)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdSyncStruct{FD: fd}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdMkdir(fpath string, mode uint32) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdMkdir)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdMkdirStruct{Path: fpath, Mode: mode}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdSymLink(target string, fpath string) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdSymLink)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdSymLinkStruct{TargetPath: target, FilePath: fpath}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdRemove(fpath string) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdRemove)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdRemoveStruct{Path: fpath}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdRmDir(fpath string) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdRmDir)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdRmDirStruct{Path: fpath}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdFsStat(fpath string) (fsi wsfsprotocol.RspFsStat, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return fsi, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdFsStat)
	if !ok {
		s.releaseClientMark(clientMark)
		return fsi, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdFsStatStruct{Path: fpath}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return fsi, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.RspFsStat{}, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	err = wsfsprotocol.ReadRspFsStatFromReader(&fsi, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdFsStat response")
		return fsi, wsfsprotocol.ErrorIO
	}
	return
}

func (s *Session) CmdReadAt(fd uint32, offset uint64, dest []byte) (uint64, uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return 0, wsfsprotocol.ErrorIO
	}

	if _, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdReadAt); !ok {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	slot := s.registerDirectRead(clientMark, dest)
	err := wsfsprotocol.CmdReadAtStruct{FD: fd, Offset: offset, Size: uint64(len(dest))}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		<-slot.done
		putDirectReadSlot(slot)
		return 0, wsfsprotocol.ErrorIO
	}
	<-slot.done
	n, code := uint64(slot.n), slot.code
	failed := slot.err != nil
	putDirectReadSlot(slot)
	if failed {
		return 0, wsfsprotocol.ErrorIO
	}
	return n, code
}

const maxWriteAtPayload int = maxFrameSize - 14 // header(2) + FD(4) + Offset(8)

func (s *Session) CmdWriteAt(fd uint32, offset uint64, data []byte) (written uint64, code uint8) {
	if len(data) <= maxWriteAtPayload {
		clientMark, ok := s.newClientMark()
		if !ok {
			return 0, wsfsprotocol.ErrorIO
		}

		connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdWriteAt)
		if !ok {
			s.releaseClientMark(clientMark)
			return 0, wsfsprotocol.ErrorIO
		}
		err := wsfsprotocol.CmdWriteAtStruct{FD: fd, Offset: offset, Data: data}.WriteAsWSMsg(s.writer, &s.writeBuf)
		s.writeDone(err)
		if err != nil {
			s.releaseClientMark(clientMark)
			return 0, wsfsprotocol.ErrorIO
		}

		rspBuf, waitErr := s.waitResponse(clientMark, connDone)
		if waitErr != nil {
			s.releaseClientMark(clientMark)
			return 0, wsfsprotocol.ErrorIO
		}
		s.releaseClientMark(clientMark)
		code = rspBuf.Bytes[1]

		if code != wsfsprotocol.ErrorOK {
			bufPool.Put(rspBuf)
			return
		}

		var rsp wsfsprotocol.RspWriteAt
		err = wsfsprotocol.ReadRspWriteAtFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
		bufPool.Put(rspBuf)
		if err != nil {
			log.Error().Err(err).Msg("Failed to decode CmdWriteAt response")
			return 0, wsfsprotocol.ErrorIO
		}
		return rsp.Written, code
	}

	stream, err := s.OpenWriteStream(fd, offset, data)
	if err != nil {
		return 0, wsfsprotocol.ErrorIO
	}
	written, code, _ = stream.Close(nil)
	if code != wsfsprotocol.ErrorOK {
		return written, code
	}

	writeErrCode, _ := stream.WriteError()
	if writeErrCode != 0 {
		return written, writeErrCode
	}

	return written, wsfsprotocol.ErrorOK
}

func (s *Session) CmdRename(old string, new string, mode uint32) (code uint8) {
	_, code = s.reliableCmd(wsfsprotocol.CmdRename, func() error {
		return wsfsprotocol.CmdRenameStruct{OldPath: old, NewPath: new, Flag: mode}.WriteAsWSMsg(s.writer, &s.writeBuf)
	})
	return code
}

func (s *Session) CmdCopyFileRange(wfd1 uint32, wfd2 uint32, off1 uint64, off2 uint64, size uint64) (copied uint64, code uint8) {
	var total uint64
	for size > 0 {
		chunk := min(size, wsfsprotocol.MaxCopyFileRangeChunk)
		n, c := s.cmdCopyFileRangeOnce(wfd1, wfd2, off1, off2, chunk)
		total += n
		if c != wsfsprotocol.ErrorOK {
			return total, c
		}
		if n == 0 || n < chunk {
			break
		}
		off1 += n
		off2 += n
		size -= n
	}
	return total, wsfsprotocol.ErrorOK
}

func (s *Session) cmdCopyFileRangeOnce(wfd1 uint32, wfd2 uint32, off1 uint64, off2 uint64, size uint64) (copied uint64, code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return 0, wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdCopyFileRange)
	if !ok {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdCopyFileRangeStruct{
		SrcFD: wfd1, DstFD: wfd2, SrcOffset: off1, DstOffset: off2, Size: size,
	}.WriteAsWSMsg(
		s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return 0, wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]

	if code != wsfsprotocol.ErrorOK {
		bufPool.Put(rspBuf)
		return
	}

	var rsp wsfsprotocol.RspCopyFileRange
	err = wsfsprotocol.ReadRspCopyFileRangeFromReader(&rsp, bytes.NewReader(rspBuf.Bytes[2:rspBuf.Written()]))
	bufPool.Put(rspBuf)
	if err != nil {
		log.Error().Err(err).Msg("Failed to decode CmdCopyFileRange response")
		return 0, wsfsprotocol.ErrorIO
	}
	return rsp.Copied, code
}

func (s *Session) CmdCloneFileRange(wfd1 uint32, wfd2 uint32, off1 uint64, off2 uint64, size uint64) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdCloneFileRange)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdCloneFileRangeStruct{
		SrcFD: wfd1, DstFD: wfd2, SrcOffset: off1, DstOffset: off2, Size: size,
	}.WriteAsWSMsg(
		s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdGetFileLock(fd uint32, fileLock wsfsprotocol.FileLockInfo) (out wsfsprotocol.FileLockInfo, code uint8) {
	return s.fileLockCmd(wsfsprotocol.CmdGetFileLock, fd, fileLock)
}

func (s *Session) CmdSetFileLock(fd uint32, fileLock wsfsprotocol.FileLockInfo) (code uint8) {
	_, code = s.fileLockCmd(wsfsprotocol.CmdSetFileLock, fd, fileLock)
	return
}

func (s *Session) CmdSetFileLockWait(fd uint32, fileLock wsfsprotocol.FileLockInfo) (code uint8) {
	_, code = s.fileLockCmd(wsfsprotocol.CmdSetFileLockWait, fd, fileLock)
	return
}

func (s *Session) CmdSetAttrByFD(wfd uint32, flag uint8, fi wsfsprotocol.FileInfo) (code uint8) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdSetAttrByFD)
	if !ok {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdSetAttrByFDStruct{FD: wfd, Flag: flag, FI: fi}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}

	rspBuf, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		s.releaseClientMark(clientMark)
		return wsfsprotocol.ErrorIO
	}
	s.releaseClientMark(clientMark)
	code = rspBuf.Bytes[1]
	bufPool.Put(rspBuf)
	return
}

func (s *Session) CmdSetXAttr(path string, key string, value []byte, mode uint32) uint8 {
	if code := s.validateXAttr(key, mode, true); code != wsfsprotocol.ErrorOK {
		return code
	}
	if s.setXAttrFits(path, key, value, mode) {
		return s.sendSetXAttr(path, key, value, mode)
	}
	if !s.autoXAttrAppend {
		return wsfsprotocol.ErrorRange
	}

	oldValue, code := s.CmdGetXAttr(path, key, mode&wsfsprotocol.XATTR_NOFOLLOW)
	oldExists := code == wsfsprotocol.ErrorOK
	if !oldExists && code != wsfsprotocol.ErrorNoXAttr {
		return code
	}

	code = s.sendSplitXAttr(path, key, value, mode)
	if code == wsfsprotocol.ErrorOK {
		return code
	}
	if rollbackCode := s.restoreXAttr(path, key, oldValue, oldExists, mode); rollbackCode != wsfsprotocol.ErrorOK {
		log.Warn().
			Str("Path", path).
			Str("Key", key).
			Uint8("WriteCode", code).
			Uint8("RollbackCode", rollbackCode).
			Msg("Xattr append rollback failed")
	}
	return code
}

func (s *Session) CmdGetXAttr(path string, key string, mode uint32) ([]byte, uint8) {
	if code := s.validateXAttr(key, mode, false); code != wsfsprotocol.ErrorOK {
		return nil, code
	}
	clientMark, ok := s.newClientMark()
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}
	defer s.releaseClientMark(clientMark)

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdGetXAttr)
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdGetXAttrStruct{Path: path, Key: key, Mode: mode}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		return nil, wsfsprotocol.ErrorIO
	}
	return s.readXAttrData(clientMark, connDone)
}

func (s *Session) CmdListXAttr(path string, mode uint32) ([]byte, uint8) {
	if !util.IsAbsPathValid(path) || mode&^wsfsprotocol.XATTR_NOFOLLOW != 0 {
		return nil, wsfsprotocol.ErrorInvalid
	}
	clientMark, ok := s.newClientMark()
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}
	defer s.releaseClientMark(clientMark)

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdListXAttr)
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdListXAttrStruct{Path: path, Mode: mode}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		return nil, wsfsprotocol.ErrorIO
	}
	data, code := s.readXAttrData(clientMark, connDone)
	if code != wsfsprotocol.ErrorOK {
		return nil, code
	}
	data, ok = s.filterXAttrList(data)
	if !ok {
		return nil, wsfsprotocol.ErrorIO
	}
	return data, wsfsprotocol.ErrorOK
}

func (s *Session) CmdRemoveXAttr(path string, key string, mode uint32) uint8 {
	if code := s.validateXAttr(key, mode, false); code != wsfsprotocol.ErrorOK {
		return code
	}
	clientMark, ok := s.newClientMark()
	if !ok {
		return wsfsprotocol.ErrorIO
	}
	defer s.releaseClientMark(clientMark)

	connDone, ok := s.beginUserRequest(clientMark, wsfsprotocol.CmdRemoveXAttr)
	if !ok {
		return wsfsprotocol.ErrorIO
	}
	err := wsfsprotocol.CmdRemoveXAttrStruct{Path: path, Key: key, Mode: mode}.WriteAsWSMsg(s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		return wsfsprotocol.ErrorIO
	}
	rsp, waitErr := s.waitResponse(clientMark, connDone)
	if waitErr != nil {
		return wsfsprotocol.ErrorIO
	}
	code := rsp.Bytes[1]
	bufPool.Put(rsp)
	return code
}

func (s *Session) sendSetXAttr(path string, key string, value []byte, mode uint32) uint8 {
	_, code := s.reliableCmd(wsfsprotocol.CmdSetXAttr, func() error {
		return wsfsprotocol.CmdSetXAttrStruct{Path: path, Flag: mode, Key: key, Value: value}.WriteAsWSMsg(s.writer, &s.writeBuf)
	})
	return code
}

func (s *Session) readXAttrData(clientMark uint8, connDone <-chan struct{}) ([]byte, uint8) {
	var data []byte
	for {
		rsp, waitErr := s.waitResponse(clientMark, connDone)
		if waitErr != nil {
			return nil, wsfsprotocol.ErrorIO
		}
		code := rsp.Bytes[1]
		if code != wsfsprotocol.ErrorOK && code != wsfsprotocol.ErrorPartialResponse {
			bufPool.Put(rsp)
			return nil, code
		}
		data = append(data, rsp.Bytes[2:rsp.Written()]...)
		bufPool.Put(rsp)
		if code == wsfsprotocol.ErrorOK {
			return data, code
		}
	}
}

func (s *Session) sendSplitXAttr(path string, key string, value []byte, mode uint32) uint8 {
	chunkSize := s.maxXAttrChunkSize(path, key, mode)
	if chunkSize == 0 {
		return wsfsprotocol.ErrorRange
	}
	chunk := value
	if len(chunk) > chunkSize {
		chunk = value[:chunkSize]
	}
	if code := s.sendSetXAttr(path, key, chunk, mode); code != wsfsprotocol.ErrorOK {
		return code
	}
	value = value[len(chunk):]
	appendMode := wsfsprotocol.SETXATTR_APPEND | mode&wsfsprotocol.XATTR_NOFOLLOW
	for len(value) > 0 {
		chunkSize = s.maxXAttrChunkSize(path, key, appendMode)
		if chunkSize == 0 {
			return wsfsprotocol.ErrorRange
		}
		chunk = value
		if len(chunk) > chunkSize {
			chunk = value[:chunkSize]
		}
		if code := s.sendSetXAttr(path, key, chunk, appendMode); code != wsfsprotocol.ErrorOK {
			return code
		}
		value = value[len(chunk):]
	}
	return wsfsprotocol.ErrorOK
}

func (s *Session) restoreXAttr(path string, key string, oldValue []byte, oldExists bool, mode uint32) uint8 {
	nofollow := mode & wsfsprotocol.XATTR_NOFOLLOW
	if !oldExists {
		return s.CmdRemoveXAttr(path, key, nofollow)
	}
	if s.setXAttrFits(path, key, oldValue, nofollow) {
		return s.sendSetXAttr(path, key, oldValue, nofollow)
	}
	return s.sendSplitXAttr(path, key, oldValue, nofollow)
}

func (s *Session) setXAttrFits(path string, key string, value []byte, mode uint32) bool {
	return 2+wsfsprotocol.GetCmdSetXAttrStructRequiredSize(wsfsprotocol.CmdSetXAttrStruct{
		Path: path, Flag: mode, Key: key, Value: value,
	}) <= wsfsprotocol.MaxCommandLength
}

func (s *Session) maxXAttrChunkSize(path string, key string, mode uint32) int {
	if !s.setXAttrFits(path, key, nil, mode) {
		return 0
	}
	low, high := 0, wsfsprotocol.MaxCommandLength
	for low < high {
		mid := low + (high-low+1)/2
		if s.setXAttrFits(path, key, make([]byte, mid), mode) {
			low = mid
		} else {
			high = mid - 1
		}
	}
	return low
}

func (s *Session) validateXAttr(key string, mode uint32, isSet bool) uint8 {
	if key == "" || strings.IndexByte(key, 0) >= 0 {
		return wsfsprotocol.ErrorInvalid
	}
	if isSet {
		switch mode & ^wsfsprotocol.XATTR_NOFOLLOW {
		case wsfsprotocol.SETXATTR_NORMAL, wsfsprotocol.SETXATTR_APPEND, wsfsprotocol.SETXATTR_CREATE, wsfsprotocol.SETXATTR_REPLACE:
		default:
			return wsfsprotocol.ErrorInvalid
		}
	} else if mode&^wsfsprotocol.XATTR_NOFOLLOW != 0 {
		return wsfsprotocol.ErrorInvalid
	}
	for _, prefix := range s.allowedXAttrPrefix {
		if strings.HasPrefix(key, prefix) {
			return wsfsprotocol.ErrorOK
		}
	}
	return wsfsprotocol.ErrorStateBlocked
}

func (s *Session) filterXAttrList(data []byte) ([]byte, bool) {
	var filtered []byte
	for len(data) > 0 {
		end := bytes.IndexByte(data, 0)
		if end <= 0 {
			return nil, false
		}
		key := string(data[:end])
		for _, prefix := range s.allowedXAttrPrefix {
			if strings.HasPrefix(key, prefix) {
				filtered = append(filtered, data[:end+1]...)
				break
			}
		}
		data = data[end+1:]
	}
	return filtered, true
}
