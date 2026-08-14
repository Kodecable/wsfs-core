//go:build !js

package wsfs

import (
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
)

func websocketAcceptOptions() *websocket.AcceptOptions {
	return &websocket.AcceptOptions{
		Subprotocols:    []string{wsfsprotocol.WSSubprotocol},
		CompressionMode: websocket.CompressionDisabled,
		ReadBufferSize:  wsfsprotocol.WebsocketReadBufferSize,
		WriteBufferSize: wsfsprotocol.WebsocketWriteBufferSize,
	}
}
