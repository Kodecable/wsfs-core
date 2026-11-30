//go:build linux

package timeval

import (
	"io/fs"

	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

// Stat returns the file metadata and the timestamps reported by the backend.
// It prefers statx so that atime, ctime and birth time are available in one
// system call; kernels or filesystems without statx support fall back to lstat
// (birth time is then reported as unknown).
func Stat(path string, followSymlink bool) (fs.FileInfo, Times, error) {
	fi, err := StatFallback(path, followSymlink)
	if err != nil {
		return nil, Times{}, err
	}

	flags := 0
	if !followSymlink {
		flags = unix.AT_SYMLINK_NOFOLLOW
	}
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, flags, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &st); err != nil {
		return fi, timesFromFileInfo(fi), nil
	}

	t := Times{
		MTime: timespecFromStatx(&st.Mtime),
		ATime: timespecFromStatx(&st.Atime),
		CTime: timespecFromStatx(&st.Ctime),
		Flags: wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_CTIME,
	}
	if st.Mask&unix.STATX_BTIME != 0 {
		t.BTime = timespecFromStatx(&st.Btime)
		t.Flags |= wsfsprotocol.TIME_BTIME
	}
	return fi, t, nil
}

func timespecFromStatx(ts *unix.StatxTimestamp) wsfsprotocol.Timespec {
	return wsfsprotocol.Timespec{Seconds: ts.Sec, Nanoseconds: int64(ts.Nsec)}
}
