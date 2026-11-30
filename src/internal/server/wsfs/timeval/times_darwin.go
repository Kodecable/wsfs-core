//go:build darwin

package timeval

import (
	"io/fs"
	"syscall"

	"wsfs-core/internal/share/wsfsprotocol"
)

func timesFromFileInfo(fi fs.FileInfo) Times {
	t := Times{MTime: FromFileInfo(fi)}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return t
	}
	t.ATime = wsfsprotocol.Timespec{Seconds: st.Atimespec.Sec, Nanoseconds: int64(st.Atimespec.Nsec)}
	t.CTime = wsfsprotocol.Timespec{Seconds: st.Ctimespec.Sec, Nanoseconds: int64(st.Ctimespec.Nsec)}
	t.BTime = wsfsprotocol.Timespec{Seconds: st.Birthtimespec.Sec, Nanoseconds: int64(st.Birthtimespec.Nsec)}
	t.Flags = wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_CTIME | wsfsprotocol.TIME_BTIME
	return t
}
