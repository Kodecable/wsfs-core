package wsfs

import (
	"fmt"
	"time"

	"wsfs-core/internal/server/config"
)

const (
	defaultLockWaitLimit = 64
	lockRetryMin         = time.Millisecond
	lockRetryMax         = 64 * time.Millisecond
)

type lockWaitOptions struct {
	limit         uint32
	slowThreshold time.Duration
	slowInterval  time.Duration
}

func ValidateLockWaitOptions(c config.WSFS) error {
	if c.LockSlowIntervalMs != 0 && time.Duration(c.LockSlowIntervalMs)*time.Millisecond < lockRetryMax {
		return fmt.Errorf("WSFS.LockSlowIntervalMs must be 0 or at least %d", lockRetryMax.Milliseconds())
	}
	return nil
}

func newLockWaitOptions(c config.WSFS) lockWaitOptions {
	o := lockWaitOptions{
		limit:         c.LockWaitLimit,
		slowThreshold: time.Duration(c.LockSlowThresholdMs) * time.Millisecond,
		slowInterval:  time.Duration(c.LockSlowIntervalMs) * time.Millisecond,
	}
	if o.limit == 0 {
		o.limit = defaultLockWaitLimit
	}
	if o.slowThreshold == 0 {
		o.slowThreshold = time.Second
	}
	if o.slowInterval == 0 {
		o.slowInterval = time.Second
	}
	return o
}
