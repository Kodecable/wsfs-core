//go:build unix

package wsfs

import (
	"io/fs"
	"syscall"
)

func fileNLink(fi fs.FileInfo) uint32 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint32(st.Nlink)
	}
	return 1
}

func fileInoHash(fi fs.FileInfo) uint64 {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return hashDevIno(uint64(st.Dev), uint64(st.Ino))
}
