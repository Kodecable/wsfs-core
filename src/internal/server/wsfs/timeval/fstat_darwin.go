//go:build darwin

package timeval

import (
	"syscall"

	"wsfs-core/internal/share/wsfsprotocol"
)

func fstatTimes(fd int) (Times, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return Times{}, err
	}
	return Times{
		MTime: wsfsprotocol.Timespec{Seconds: st.Mtimespec.Sec, Nanoseconds: int64(st.Mtimespec.Nsec)},
		ATime: wsfsprotocol.Timespec{Seconds: st.Atimespec.Sec, Nanoseconds: int64(st.Atimespec.Nsec)},
		CTime: wsfsprotocol.Timespec{Seconds: st.Ctimespec.Sec, Nanoseconds: int64(st.Ctimespec.Nsec)},
		BTime: wsfsprotocol.Timespec{Seconds: st.Birthtimespec.Sec, Nanoseconds: int64(st.Birthtimespec.Nsec)},
		Flags: wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_CTIME | wsfsprotocol.TIME_BTIME,
	}, nil
}
