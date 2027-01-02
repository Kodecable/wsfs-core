package session

import (
	"bytes"
	"errors"
	"os"

	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/rs/zerolog/log"
)

type readDirPlusResult struct {
	list []DirItem
	code uint8
}

// A non-nil rootCh means ROOT is still being built. After publishing ROOT
// the slice is fixed, and only the active directory can receive children.
type readDirPlusParser struct {
	rootCh   chan<- readDirPlusResult
	list     []DirItem
	pending  []int
	active   *DirItem
	children []DirItem
}

func (p *readDirPlusParser) publishRoot(code uint8) {
	if p.rootCh == nil {
		return
	}
	result := readDirPlusResult{code: code}
	if code == wsfsprotocol.ErrorOK {
		result.list = p.list
	}
	p.rootCh <- result
	p.rootCh = nil
}

func (p *readDirPlusParser) finishSection(commit bool) {
	if p.active == nil {
		return
	}
	if commit {
		p.active.Child = p.children
	}
	close(p.active.childReady)
	p.active = nil
	p.children = nil
}

func (p *readDirPlusParser) finish(code uint8) {
	p.finishSection(code == wsfsprotocol.ErrorOK)
	for _, idx := range p.pending {
		close(p.list[idx].childReady)
	}
	p.publishRoot(code)
}

func (p *readDirPlusParser) parseFrame(payload []byte) error {
	r := bytes.NewReader(payload)
	for r.Len() > 0 {
		marker, _ := r.ReadByte()
		switch marker {
		case wsfsprotocol.READDIRPLUS_INDICATOR_CONTINUE:
			var d wsfsprotocol.Dirent
			if err := wsfsprotocol.ReadDirentFromReader(&d, r); err != nil {
				return err
			}
			if p.rootCh != nil {
				item := makeDirItemFromDirent(&d)
				if d.FI.Mode&uint32(os.ModeDir) != 0 {
					item.childReady = make(chan struct{})
					p.pending = append(p.pending, len(p.list))
				}
				p.list = append(p.list, item)
			} else if p.active != nil {
				p.children = append(p.children, makeDirItemFromDirent(&d))
			}
		case wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH:
			p.publishRoot(wsfsprotocol.ErrorOK)
			p.finishSection(true)
			if len(p.pending) == 0 {
				return errors.New("unexpected prefetch section")
			}
			p.active = &p.list[p.pending[0]]
			p.pending = p.pending[1:]
			p.children = []DirItem{} // A committed empty directory differs from an uncached one.
		case wsfsprotocol.READDIRPLUS_INDICATOR_PREFETCH_ABORT:
			p.publishRoot(wsfsprotocol.ErrorOK)
			p.finishSection(false)
		default:
			return errors.New("unknown ReadDirPlus indicator")
		}
	}
	return nil
}

func (s *Session) parseReadDirPlus(mark uint8, connDone <-chan struct{}, rootCh chan<- readDirPlusResult) {
	defer s.releaseClientMark(mark)
	p := readDirPlusParser{rootCh: rootCh}
	for {
		rsp, err := s.waitResponse(mark, connDone)
		if err != nil {
			p.finish(wsfsprotocol.ErrorIO)
			return
		}
		code := rsp.Bytes[1]
		if code == wsfsprotocol.ErrorOK || code == wsfsprotocol.ErrorPartialResponse {
			if err := p.parseFrame(rsp.Bytes[2:rsp.Written()]); err != nil {
				log.Error().Err(err).Msg("Failed to parse ReadDirPlus")
				code = wsfsprotocol.ErrorIO
			}
		}
		bufPool.Put(rsp)
		if code != wsfsprotocol.ErrorPartialResponse {
			p.finish(code)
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
	go s.parseReadDirPlus(clientMark, connDone, rootCh)

	result := <-rootCh
	return result.list, result.code
}
