//go:build unix

package webdav

import (
	"errors"
	"syscall"
)

func isNoSpace(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func isFileTooLarge(err error) bool {
	return errors.Is(err, syscall.EFBIG)
}

func isNotDir(err error) bool {
	return errors.Is(err, syscall.ENOTDIR)
}
