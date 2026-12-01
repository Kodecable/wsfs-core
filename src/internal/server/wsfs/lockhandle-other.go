//go:build unix && !linux

package wsfs

import (
	"syscall"
)

// Locks are implemented on Linux only. The other Unix systems report the
// operations as unsupported instead of emulating them.

func lockFileID(int) (dev, ino uint64, err error) {
	return 0, 0, syscall.ENOTSUP
}

func openLockHandle(int) (int, error) {
	return -1, syscall.ENOTSUP
}

func setFlock(int, uint8, bool) error {
	return syscall.ENOTSUP
}
