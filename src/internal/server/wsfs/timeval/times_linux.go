//go:build linux

package timeval

import (
	"io/fs"
	"syscall"

	"wsfs-core/internal/share/wsfsprotocol"
)

// timesFromFileInfo is the fallback for systems without statx: lstat reports
// atime and ctime but not birth time.
func timesFromFileInfo(fi fs.FileInfo) Times {
	t := Times{MTime: FromFileInfo(fi)}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return t
	}
	t.ATime = wsfsprotocol.Timespec{Seconds: int64(st.Atim.Sec), Nanoseconds: int64(st.Atim.Nsec)}
	t.CTime = wsfsprotocol.Timespec{Seconds: int64(st.Ctim.Sec), Nanoseconds: int64(st.Ctim.Nsec)}
	t.Flags = wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_CTIME
	return t
}
