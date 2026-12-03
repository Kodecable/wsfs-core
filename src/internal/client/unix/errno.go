//go:build unix

package unix

import (
	"syscall"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/rs/zerolog/log"
)

var errorCodeMap = map[uint8]syscall.Errno{
	wsfsprotocol.ErrorOK:                 syscall.Errno(0),
	wsfsprotocol.ErrorUnknown:            syscall.EIO,
	wsfsprotocol.ErrorAccessRestricted:   syscall.EACCES,
	wsfsprotocol.ErrorBusy:               syscall.EBUSY,
	wsfsprotocol.ErrorExists:             syscall.EEXIST,
	wsfsprotocol.ErrorTooLong:            syscall.ENAMETOOLONG,
	wsfsprotocol.ErrorInvalid:            syscall.EINVAL,
	wsfsprotocol.ErrorInvalidFD:          syscall.EBADF,
	wsfsprotocol.ErrorNotExists:          syscall.ENOENT,
	wsfsprotocol.ErrorLoop:               syscall.ELOOP,
	wsfsprotocol.ErrorNoSpace:            syscall.ENOSPC,
	wsfsprotocol.ErrorFileTooBig:         syscall.EFBIG,
	wsfsprotocol.ErrorNotEmpty:           syscall.ENOTEMPTY,
	wsfsprotocol.ErrorType:               syscall.ENOTDIR,
	wsfsprotocol.ErrorIO:                 syscall.EIO,
	wsfsprotocol.ErrorNotSupport:         syscall.ENOTSUP,
	wsfsprotocol.ErrorStateBlocked:       syscall.EPERM,
	wsfsprotocol.ErrorSpecialFileBlocked: syscall.ETXTBSY,
	wsfsprotocol.ErrorCrossDevice:        syscall.EXDEV,
	wsfsprotocol.ErrorRange:              syscall.ERANGE,
	//syscall.EMLINK:       wsfsprotocol.ErrorLinkMax,
}

func errnoFromCode(code uint8) syscall.Errno {
	if errno, ok := errorCodeMap[code]; ok {
		return errno
	}
	log.Error().Uint8("Code", code).Msg("Unknown WSFS error code")
	return syscall.EIO
}
