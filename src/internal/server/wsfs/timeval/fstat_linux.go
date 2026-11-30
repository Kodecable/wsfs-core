//go:build linux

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
		MTime: wsfsprotocol.Timespec{Seconds: int64(st.Mtim.Sec), Nanoseconds: int64(st.Mtim.Nsec)},
		ATime: wsfsprotocol.Timespec{Seconds: int64(st.Atim.Sec), Nanoseconds: int64(st.Atim.Nsec)},
		CTime: wsfsprotocol.Timespec{Seconds: int64(st.Ctim.Sec), Nanoseconds: int64(st.Ctim.Nsec)},
		Flags: wsfsprotocol.TIME_ATIME | wsfsprotocol.TIME_CTIME,
	}, nil
}
