package wsfs

import (
	"io"
	"math"

	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"
)

const maxReadRetries = 3

func (h *fileHandle) readLimit() uint64 {
	if h.direct {
		return maxReadPayLoad / directIOAlignment * directIOAlignment
	}
	return maxReadPayLoad
}

func (s *session) cmdRead(mark uint8, req wsfsprotocol.CmdReadStruct) {
	s.readFile(mark, req.FD, 0, req.Size, false)
}

func (s *session) cmdReadAt(mark uint8, req wsfsprotocol.CmdReadAtStruct) {
	s.readFile(mark, req.FD, req.Offset, req.Size, true)
}

func (s *session) readFile(mark uint8, fd uint32, off, size uint64, positioned bool) {
	h, ok := s.loadFD(fd)
	if !ok {
		s.writeRspError(mark, wsfsprotocol.ErrorInvalidFD, "bad fd")
		return
	}
	if positioned && off > math.MaxInt64 {
		s.writeRspError(mark, wsfsprotocol.ErrorInvalid, "offset out of range")
		return
	}
	s.sendRead(mark, off, size, h.readLimit(), func(p []byte, off uint64) (int, error) {
		return h.read(p, off, positioned)
	})
}

func (s *session) sendRead(mark uint8, off, size, limit uint64, read func([]byte, uint64) (int, error)) {
	buf := bufPool.Get().(*util.Buffer)
	defer putBuf(buf)
	frame := buf.Bytes
	frame[0] = mark
	for {
		want := min(size, limit)
		n, code := readChunk(frame[2:2+want], off, want < size, read)
		if code != wsfsprotocol.ErrorOK && code != wsfsprotocol.ErrorPartialResponse {
			s.writeRspError(mark, code, "read failed")
			return
		}
		frame[1] = code
		s.write(frame[:2+n])
		if code == wsfsprotocol.ErrorOK {
			return
		}
		off += want
		size -= want
	}
}

// Only EOF permits a successful short response. The retry budget starts
// over for each chunk and excludes EINTR handled by the Unix syscall wrapper.
func readChunk(dst []byte, off uint64, more bool, read func([]byte, uint64) (int, error)) (int, uint8) {
	total := 0
	for retries := 0; total < len(dst); retries++ {
		n, err := read(dst[total:], off+uint64(total))
		if err == io.EOF {
			return total + n, wsfsprotocol.ErrorOK
		}
		if err != nil {
			return 0, wsfsErrCode(err)
		}
		total += n
		if total < len(dst) && retries == maxReadRetries {
			return 0, wsfsprotocol.ErrorBusy
		}
	}
	if more {
		return total, wsfsprotocol.ErrorPartialResponse
	}
	return total, wsfsprotocol.ErrorOK
}
