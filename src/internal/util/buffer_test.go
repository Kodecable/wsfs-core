package util

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestBufferReadFrom(t *testing.T) {
	tests := []struct {
		name     string
		capacity int
		prefix   string
		reader   io.Reader
		wantRead int64
		wantData string
		wantErr  error
	}{
		{
			name:     "short stream",
			capacity: 8,
			reader:   strings.NewReader("data"),
			wantRead: 4,
			wantData: "data",
		},
		{
			name:     "exact capacity",
			capacity: 4,
			reader:   strings.NewReader("data"),
			wantRead: 4,
			wantData: "data",
		},
		{
			name:     "over capacity",
			capacity: 4,
			reader:   strings.NewReader("extra"),
			wantRead: 5,
			wantData: "extr",
			wantErr:  io.ErrShortBuffer,
		},
		{
			name:     "preserves prefix",
			capacity: 8,
			prefix:   "ok:",
			reader:   strings.NewReader("data"),
			wantRead: 4,
			wantData: "ok:data",
		},
		{
			name:     "returns source error after partial read",
			capacity: 8,
			reader:   &partialErrorReader{data: "data", err: errReaderFailed},
			wantRead: 4,
			wantData: "data",
			wantErr:  errReaderFailed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			buffer := NewBuffer(test.capacity)
			if _, err := buffer.Write([]byte(test.prefix)); err != nil {
				t.Fatalf("write prefix: %v", err)
			}

			gotRead, gotErr := buffer.ReadFrom(test.reader)
			if gotRead != test.wantRead {
				t.Errorf("read bytes = %d, want %d", gotRead, test.wantRead)
			}
			if !errors.Is(gotErr, test.wantErr) {
				t.Errorf("error = %v, want %v", gotErr, test.wantErr)
			}
			if gotData := string(buffer.Bytes[:buffer.Written()]); gotData != test.wantData {
				t.Errorf("buffer = %q, want %q", gotData, test.wantData)
			}
		})
	}
}

func TestBufferReadFromIsSelectedByCopy(t *testing.T) {
	buffer := NewBuffer(4)
	read, err := io.Copy(buffer, readOnlyReader{Reader: strings.NewReader("extra")})

	if read != 5 {
		t.Errorf("read bytes = %d, want 5", read)
	}
	if !errors.Is(err, io.ErrShortBuffer) {
		t.Errorf("error = %v, want %v", err, io.ErrShortBuffer)
	}
	if got := string(buffer.Bytes[:buffer.Written()]); got != "extr" {
		t.Errorf("buffer = %q, want %q", got, "extr")
	}
}

var errReaderFailed = errors.New("reader failed")

type partialErrorReader struct {
	data string
	err  error
	done bool
}

func (r *partialErrorReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	return copy(p, r.data), nil
}

type readOnlyReader struct {
	io.Reader
}
