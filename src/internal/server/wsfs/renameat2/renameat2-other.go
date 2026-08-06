//go:build !linux && !freebsd

package renameat2

import "syscall"

func Renameat2(_ int, _ string, _ int, _ string, _ uint32) error {
	return syscall.ENOTSUP
}
