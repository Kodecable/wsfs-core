package wsfsprotocol

import (
	"bytes"
	"encoding/binary"
	"testing"
	"wsfs-core/internal/util"
)

type captureMessageWriter struct {
	parts      [][]byte
	finalCalls int
}

func (w *captureMessageWriter) Write(p []byte) (int, error) {
	return len(p), nil
}

func (w *captureMessageWriter) Close() error {
	return nil
}

func (w *captureMessageWriter) WriteAndClose(p []byte) error {
	w.parts = [][]byte{p}
	w.finalCalls++
	return nil
}

func (w *captureMessageWriter) WritePartsAndClose(parts ...[]byte) error {
	w.parts = parts
	w.finalCalls++
	return nil
}

func (w *captureMessageWriter) Abort() {}

func TestHotWriteStructWireBytes(t *testing.T) {
	data := []byte{0xaa, 0xbb, 0xcc}

	tests := []struct {
		name   string
		encode func(*captureMessageWriter, *[]byte) error
		want   []byte
	}{
		{
			name: "write",
			encode: func(w *captureMessageWriter, scratch *[]byte) error {
				return (CmdWriteStruct{FD: 0x11223344, Data: data}).WriteAsWSMsg(w, scratch)
			},
			want: append(appendLE32(0x11223344), data...),
		},
		{
			name: "write-at",
			encode: func(w *captureMessageWriter, scratch *[]byte) error {
				return (CmdWriteAtStruct{FD: 0x11223344, Offset: 0x0102030405060708, Data: data}).WriteAsWSMsg(w, scratch)
			},
			want: append(appendLE64(appendLE32(0x11223344), 0x0102030405060708), data...),
		},
		{
			name: "stream-open",
			encode: func(w *captureMessageWriter, scratch *[]byte) error {
				return (CmdWriteStreamOpenStruct{FD: 0x11223344, Offset: 0x0102030405060708, Data: data}).WriteAsWSMsg(w, scratch)
			},
			want: append(appendLE64(appendLE32(0x11223344), 0x0102030405060708), data...),
		},
		{
			name: "stream-data",
			encode: func(w *captureMessageWriter, scratch *[]byte) error {
				return (CmdWriteStreamDataStruct{Data: data, IsEnd: 1}).WriteAsWSMsg(w, scratch)
			},
			want: append([]byte{1}, data...),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &captureMessageWriter{}
			scratch := make([]byte, 0, 16)
			if err := tt.encode(w, &scratch); err != nil {
				t.Fatal(err)
			}
			if w.finalCalls != 1 {
				t.Fatalf("final calls = %d, want 1", w.finalCalls)
			}
			if len(w.parts) != 2 {
				t.Fatalf("parts = %d, want prefix and payload", len(w.parts))
			}
			if len(w.parts[1]) != 0 && &w.parts[1][0] != &data[0] {
				t.Fatal("payload was copied into the protocol scratch buffer")
			}
			if got := bytes.Join(w.parts, nil); !bytes.Equal(got, tt.want) {
				t.Fatalf("wire = %x, want %x", got, tt.want)
			}
		})
	}
}

func TestWriteToBuffer(t *testing.T) {
	data := []byte{0xaa, 0xbb, 0xcc}
	buf := util.NewBuffer(GetCmdWriteStructRequiredSize(CmdWriteStruct{Data: data}))
	if err := (CmdWriteStruct{FD: 0x11223344, Data: data}).WriteToBuffer(buf); err != nil {
		t.Fatal(err)
	}
	want := append(appendLE32(0x11223344), data...)
	if got := buf.Bytes[:buf.Written()]; !bytes.Equal(got, want) {
		t.Fatalf("buffer = %x, want %x", got, want)
	}
}

func appendLE32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func appendLE64(b []byte, v uint64) []byte {
	var encoded [8]byte
	binary.LittleEndian.PutUint64(encoded[:], v)
	return append(b, encoded[:]...)
}
