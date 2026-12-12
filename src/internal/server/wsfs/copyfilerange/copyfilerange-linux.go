//go:build linux

package copyfilerange

import (
	"errors"

	"golang.org/x/sys/unix"
)

// copyFallbackBufSize bounds one userspace copy step. The kernel's own generic
// copy moves 16-page chunks through a pipe, and throughput does not change
// measurably between 16 KiB and 1 MiB, so a single 64 KiB buffer keeps the
// fallback simple.
const copyFallbackBufSize = 64 << 10

// CopyFileRange copies a range with the copy_file_range syscall, and when the
// kernel refuses the copy with EOPNOTSUPP or EXDEV the range is copied in
// userspace instead of failing the request. Those errors tell the client kernel
// to repeat the whole copy through the mount, which moves every byte over the
// protocol twice.
//
// A copy that made progress before an error is reported as a short count with a
// nil error, matching copy_file_range. The daemon still reports the error when
// nothing was copied, and the failing operation is repeated by the next
// request, so the error surfaces there.
func CopyFileRange(rfd int, roff *int64, wfd int, woff *int64, len int, flags int) (int, error) {
	n, err := unix.CopyFileRange(rfd, roff, wfd, woff, len, flags)
	if n < 0 {
		// The syscall wrapper reports -1 on error, while the count is only
		// meaningful when it is non-negative.
		n = 0
	}
	if err == nil || n > 0 || !canFallback(err) {
		return n, err
	}
	return copyFileRangeFallback(rfd, roff, wfd, woff, len)
}

func canFallback(err error) bool {
	// On Linux ENOTSUP and EOPNOTSUPP are the same value, so one check covers
	// both spellings.
	return errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV)
}

// copyFileRangeFallback copies length bytes with pread/pwrite. Both offsets are
// explicit and the descriptor positions stay untouched, as copy_file_range
// requires. copied always counts what was actually written, so a short write
// never advances the offsets past data that did not reach the destination.
func copyFileRangeFallback(rfd int, roff *int64, wfd int, woff *int64, length int) (copied int, err error) {
	defer func() {
		*roff += int64(copied)
		*woff += int64(copied)
	}()

	buf := make([]byte, copyFallbackBufSize)
	for copied < length {
		want := min(length-copied, len(buf))
		n, readErr := unix.Pread(rfd, buf[:want], *roff+int64(copied))
		if readErr != nil {
			return copied, readErr
		}
		if n == 0 {
			return copied, nil
		}

		written, writeErr := unix.Pwrite(wfd, buf[:n], *woff+int64(copied))
		copied += written
		if writeErr != nil {
			return copied, writeErr
		}
		if written == 0 {
			// A regular file does not write zero bytes without an error;
			// reporting EOF here would silently truncate the copy.
			return copied, unix.EIO
		}
		if written < n {
			return copied, nil
		}
	}
	return copied, nil
}
