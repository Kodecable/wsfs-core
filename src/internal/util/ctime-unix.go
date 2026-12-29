//go:build aix || dragonfly || linux || openbsd || solaris

package util

import (
	"io/fs"
	"syscall"
	"time"
)

// CTime returns the file status change time when available.
func CTime(fi fs.FileInfo) (time.Time, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return time.Time{}, false
	}
	return time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)), true
}
