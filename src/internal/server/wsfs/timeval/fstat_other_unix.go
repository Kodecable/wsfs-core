//go:build unix && !linux && !darwin && !freebsd

package timeval

import "golang.org/x/sys/unix"

// fstatTimes is not implemented on this platform. Setting both timestamps
// explicitly still works; omitting one is reported as unsupported.
func fstatTimes(fd int) (Times, error) {
	return Times{}, unix.ENOTSUP
}
