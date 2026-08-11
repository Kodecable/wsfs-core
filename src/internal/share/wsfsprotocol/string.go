package wsfsprotocol

import (
	"errors"
	"io"
	"unsafe"
)

var ErrStringTooLong = errors.New("wsfsprotocol: string too long")

func ReadStrFromReader(r io.Reader, s *string) (err error) {
	size, err := readStrLenPrefix(r)
	if err != nil {
		return err
	}

	if size == 0 {
		*s = ""
		return nil
	}

	buf := make([]byte, size)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	*s = unsafe.String(unsafe.SliceData(buf), len(buf))

	return nil
}
