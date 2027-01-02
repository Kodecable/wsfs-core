//go:build unix

package wsfs

import (
	"io/fs"
	"syscall"
	"testing"

	"wsfs-core/internal/share/wsfsprotocol"
)

// getattr, readdir and readdirplus used to pass errors through the coarse
// osErrCode mapping, which collapsed ENAMETOOLONG, ENOTDIR, ELOOP, ENOSPC and
// others into ErrorUnknown (EIO on the client). They now use wsfsErrCode.
func TestWsfsErrCodeKeepsErrno(t *testing.T) {
	cases := []struct {
		err  error
		want uint8
	}{
		{syscall.ENAMETOOLONG, wsfsprotocol.ErrorTooLong},
		{syscall.ENOTDIR, wsfsprotocol.ErrorType},
		{syscall.ELOOP, wsfsprotocol.ErrorLoop},
		{syscall.ENOSPC, wsfsprotocol.ErrorNoSpace},
		{syscall.ENOSYS, wsfsprotocol.ErrorNotSupport},
		{&fs.PathError{Op: "stat", Path: "/x", Err: syscall.ENAMETOOLONG}, wsfsprotocol.ErrorTooLong},
	}
	for _, tc := range cases {
		if got := wsfsErrCode(tc.err); got != tc.want {
			t.Errorf("wsfsErrCode(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}
