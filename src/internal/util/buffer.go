package util

import (
	"io"
)

//const stringBufferInitalSize int = 64
//const nulChar byte = 0x00

type Buffer struct {
	Bytes   []byte
	written int
}

func NewBuffer(size int) *Buffer {
	return &Buffer{
		Bytes: make([]byte, size),
	}
}

var _ = (io.Writer)((*Buffer)(nil))
var _ = (io.ReaderFrom)((*Buffer)(nil))

func (b *Buffer) Write(d []byte) (n int, err error) {
	size := len(d)
	if avail := len(b.Bytes) - b.written; size > avail {
		size = avail
		err = io.ErrShortWrite
	}
	n = copy(b.Bytes[b.written:], d[:size])
	b.written += n
	return
}

// ReadFrom reads one bounded stream into the unused part of the buffer.
// It verifies that a full buffer is also the end of the source stream.
func (b *Buffer) ReadFrom(r io.Reader) (int64, error) {
	var total int64
	for {
		if b.written == len(b.Bytes) {
			var extra [1]byte
			n, err := r.Read(extra[:])
			total += int64(n)
			if n > 0 {
				return total, io.ErrShortBuffer
			}
			if err == io.EOF {
				return total, nil
			}
			if err != nil {
				return total, err
			}
			continue
		}

		n, err := r.Read(b.Bytes[b.written:])
		b.written += n
		total += int64(n)
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

func (b *Buffer) Written() int {
	return b.written
}

func (b *Buffer) Done() []byte {
	n := b.written
	b.written = 0
	return b.Bytes[:n]
}

func (b *Buffer) Grow(n int) {
	b.written += n
}

func (b *Buffer) Reset() {
	b.written = 0
}
