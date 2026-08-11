package wsfs

import (
	"net/http"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
)

const (
	websocketReadBufferSize  = 1024
	websocketWriteBufferSize = 16 * 1024
)

func (h *Handler) upgrade(rsp http.ResponseWriter, req *http.Request, resumeId string) (*websocket.Conn, error) {
	if len(resumeId) != 0 {
		rsp.Header().Set("X-Wsfs-Resume", resumeId)
	}
	conn, err := websocket.Accept(rsp, req, websocketAcceptOptions())
	if err != nil {
		return nil, err
	}
	if conn.Subprotocol() != wsfsprotocol.WSSubprotocol {
		return nil, ErrBadSubprotocol
	}
	return conn, nil
}
