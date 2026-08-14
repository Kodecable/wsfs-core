//go:build !js

package client

import (
	"net/http"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
)

func httpDialOptions(hc *http.Client, hh http.Header) *websocket.DialOptions {
	return &websocket.DialOptions{
		HTTPClient:      hc,
		HTTPHeader:      hh,
		CompressionMode: websocket.CompressionDisabled,
		ReadBufferSize:  wsfsprotocol.WebsocketReadBufferSize,
		WriteBufferSize: wsfsprotocol.WebsocketWriteBufferSize,
	}
}
