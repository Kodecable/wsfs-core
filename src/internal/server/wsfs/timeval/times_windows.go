//go:build windows

package timeval

import (
	"io/fs"
	"syscall"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

// Windows has no ctime; creation time is reported as birth time.
func timesFromFileInfo(fi fs.FileInfo) Times {
	t := Times{MTime: FromFileInfo(fi)}
	st, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return t
	}
	t.ATime = FromTime(time.Unix(0, st.LastAccessTime.Nanoseconds()))
	t.BTime = FromTime(time.Unix(0, st.CreationTime.Nanoseconds()))
	t.Flags = wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_BTIME
	return t
}
