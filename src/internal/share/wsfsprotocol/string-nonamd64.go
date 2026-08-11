//go:build !amd64

package wsfsprotocol

import (
	"encoding/binary"
	"io"
)

func readStrLenPrefix(r io.Reader) (length uint16, err error) {
	var buf [2]byte
	if _, err = io.ReadFull(r, buf[:]); err != nil {
		return
	}
	length = (uint16)(binary.LittleEndian.Uint16(buf[0:]))
	return
}
