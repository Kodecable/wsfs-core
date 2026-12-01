//go:build linux

package wsfs

import (
	"strconv"
	"syscall"

	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

// lockFileID returns the backend identity of an open file, so that locks of
// the same owner reached through different client descriptors share one
// handle.
func lockFileID(fd int) (dev, ino uint64, err error) {
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Dev), st.Ino, nil
}

// openLockHandle opens a new description of the file behind fd. The descriptor
// is used only to carry locks; the client keeps using its own descriptor for
// IO.
//
// The handle is shared by every descriptor through which one owner reaches the
// file: it is keyed by (device, inode, owner). Whichever descriptor creates it
// first decides its access mode, and fcntl requires a writable description for
// write locks. So if a read-only descriptor happened to create the handle, a
// write lock that the same owner takes through its read-write descriptor would
// fail with EBADF even though the file is writable. The handle therefore opens
// read-write whenever the file allows it, and only falls back to the
// descriptor's own mode when the file itself cannot be opened for writing; in
// that case a write lock correctly fails with EBADF.
func openLockHandle(fd int) (int, error) {
	path := "/proc/self/fd/" + strconv.Itoa(fd)
	if handle, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0); err == nil {
		//log.Debug().Int("Handle", handle).Int("Mode", unix.O_RDWR).Msg("lock handle descriptor")
		return handle, nil
	}

	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return -1, err
	}
	mode := flags & unix.O_ACCMODE
	handle, err := unix.Open(path, mode|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	//log.Debug().Int("Handle", handle).Int("Mode", mode).Msg("lock handle descriptor")
	return handle, nil
}

// setFlock applies a whole-file lock in the kernel's flock domain, which is
// independent of the fcntl locks used for the POSIX_OFD domain.
func setFlock(fd int, typ uint8, blocking bool) error {
	var op int
	switch typ {
	case wsfsprotocol.FILELOCK_READLOCK:
		op = unix.LOCK_SH
	case wsfsprotocol.FILELOCK_WRITELOCK:
		op = unix.LOCK_EX
	case wsfsprotocol.FILELOCK_UNLOCK:
		op = unix.LOCK_UN
	default:
		return syscall.EINVAL
	}
	if !blocking && typ != wsfsprotocol.FILELOCK_UNLOCK {
		op |= unix.LOCK_NB
	}
	return unix.Flock(fd, op)
}
