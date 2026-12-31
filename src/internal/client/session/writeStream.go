package session

import (
	"bytes"
	"errors"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/rs/zerolog/log"
)

const (
	maxWriteStreamOpenPayload int = maxFrameSize - 14 // header(2) + FD(4) + Offset(8)
	maxWriteStreamDataPayload int = maxFrameSize - 3  // header(2) + IsEnd(1)
)

type WriteStream struct {
	session      *Session
	clientMark   uint8
	connDone     <-chan struct{}
	writeErrCode uint8
	writeErrDesc string
	closed       bool
	direct       bool
}

func (s *Session) OpenWriteStream(fd uint32, offset uint64, first []byte) (*WriteStream, error) {
	clientMark, ok := s.newClientMark()
	if !ok {
		return nil, errWriteStreamIO
	}
	stream := &WriteStream{
		session:    s,
		clientMark: clientMark,
	}

	_, stream.direct = s.directFDs.Load(fd)
	size := writeChunkSize(len(first), maxWriteStreamOpenPayload, stream.direct)
	firstChunk, rest := first[:size], first[size:]

	connDone, ok := s.beginRequest(clientMark, wsfsprotocol.CmdWriteStreamOpen)
	if !ok {
		s.releaseClientMark(clientMark)
		return nil, errWriteStreamIO
	}
	stream.connDone = connDone
	err := wsfsprotocol.CmdWriteStreamOpenStruct{
		FD:     fd,
		Offset: offset,
		Data:   firstChunk,
	}.WriteAsWSMsg(
		s.writer, &s.writeBuf)
	s.writeDone(err)
	if err != nil {
		stream.closed = true
		stream.abortAndRelease()
		return nil, errWriteStreamIO
	}

	if len(rest) > 0 {
		if err := stream.Write(rest); err != nil {
			stream.closed = true
			stream.abortAndRelease()
			return nil, err
		}
	}

	return stream, nil
}

func (ws *WriteStream) Write(data []byte) error {
	if ws.closed {
		return errWriteStreamClosed
	}

	for len(data) > 0 {
		chunk := data[:writeChunkSize(len(data), maxWriteStreamDataPayload, ws.direct)]

		if !ws.session.beginStreamRequest(ws.clientMark, wsfsprotocol.CmdWriteStreamData, ws.connDone) {
			return errWriteStreamIO
		}
		err := wsfsprotocol.CmdWriteStreamDataStruct{
			Data:  chunk,
			IsEnd: 0,
		}.WriteAsWSMsg(
			ws.session.writer, &ws.session.writeBuf)
		ws.session.writeDone(err)
		if err != nil {
			return errWriteStreamIO
		}

		data = data[len(chunk):]
	}

	return nil
}

func (ws *WriteStream) WriteError() (uint8, string) {
	return ws.writeErrCode, ws.writeErrDesc
}

// abortAndRelease waits for the stream's dead connection to stop delivering
// responses, draining any buffered error frames along the way so that
// readLoop cannot block and the mark is clean before reuse.
func (ws *WriteStream) abortAndRelease() {
	for {
		select {
		case rsp := <-ws.session.responses[ws.clientMark]:
			bufPool.Put(rsp)
		case <-ws.connDone:
			for {
				select {
				case rsp := <-ws.session.responses[ws.clientMark]:
					bufPool.Put(rsp)
				default:
					ws.session.releaseClientMark(ws.clientMark)
					return
				}
			}
		}
	}
}

func (ws *WriteStream) Close(last []byte) (written uint64, code uint8, desc string) {
	if ws.closed {
		return 0, wsfsprotocol.ErrorInvalid, "write stream already closed"
	}

	if len(last) > maxWriteStreamDataPayload {
		prefix := len(last) - maxWriteStreamDataPayload
		if ws.direct {
			// Keep the start of the final frame aligned even for a short tail.
			prefix += (-prefix) & (directIOAlignment - 1)
		}
		if err := ws.Write(last[:prefix]); err != nil {
			ws.closed = true
			ws.abortAndRelease()
			return 0, wsfsprotocol.ErrorUnknown, err.Error()
		}
		last = last[prefix:]
	}
	ws.closed = true

	if !ws.session.beginStreamRequest(ws.clientMark, wsfsprotocol.CmdWriteStreamData, ws.connDone) {
		ws.abortAndRelease()
		return 0, wsfsprotocol.ErrorUnknown, ErrConnectionLost.Error()
	}
	err := wsfsprotocol.CmdWriteStreamDataStruct{
		Data:  last,
		IsEnd: 1,
	}.WriteAsWSMsg(
		ws.session.writer, &ws.session.writeBuf)
	ws.session.writeDone(err)
	if err != nil {
		ws.abortAndRelease()
		return 0, wsfsprotocol.ErrorUnknown, err.Error()
	}

	defer ws.session.releaseClientMark(ws.clientMark)

	return ws.waitCloseResponse()
}

func (ws *WriteStream) waitCloseResponse() (written uint64, code uint8, desc string) {
	for {
		rsp, waitErr := ws.session.waitResponse(ws.clientMark, ws.connDone)
		if waitErr != nil {
			return 0, wsfsprotocol.ErrorUnknown, waitErr.Error()
		}
		code = rsp.Bytes[1]
		payload := rsp.Bytes[2:rsp.Written()]

		switch code {
		case wsfsprotocol.ErrorOK:
			var closeRsp wsfsprotocol.RspWriteStreamClose
			err := wsfsprotocol.ReadRspWriteStreamCloseFromReader(&closeRsp, bytes.NewReader(payload))
			bufPool.Put(rsp)
			if err != nil {
				log.Error().Err(err).Msg("Failed to decode WriteStream close response")
				return 0, wsfsprotocol.ErrorUnknown, "bad close response"
			}
			return closeRsp.Written, code, ""
		default:
			errDesc := readRspErrorDesc(payload)
			if ws.writeErrCode == 0 {
				ws.writeErrCode = code
				ws.writeErrDesc = errDesc
			}
			bufPool.Put(rsp)
		}
	}
}

var (
	errWriteStreamIO     = errors.New("write stream I/O error")
	errWriteStreamClosed = errors.New("write stream closed")
)
