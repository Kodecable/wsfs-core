//go:build darwin || freebsd || netbsd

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
	return time.Unix(int64(st.Ctimespec.Sec), int64(st.Ctimespec.Nsec)), true
}
