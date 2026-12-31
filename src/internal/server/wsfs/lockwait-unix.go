//go:build unix

package wsfs

import (
	"sync"
	"sync/atomic"
	"time"

	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"
)

type lockWaiter struct {
	mark         uint8
	fd           uint32
	original     *fileHandle
	lock         wsfsprotocol.FileLockInfo
	fastDuration time.Duration

	// Only POSIX_OFD waits retain an owner description.
	key    lockHandleKey
	handle *lockHandle
}

type lockWaitQueue struct {
	once     sync.Once
	incoming chan lockWaiter
	// Includes requests in transit and those currently being retried.
	count atomic.Uint32
}

// Called by an active reliable command, before its goroutine returns. The
// worker belongs to the session and survives disconnects just like the locks.
func (s *session) queueLockWait(w lockWaiter) bool {
	q := &s.lockWaits
	q.once.Do(func() {
		q.incoming = make(chan lockWaiter, s.lockWaitOpts.limit)
		// The caller may already hold the last reliable command slot.
		s.lockWaitGroup.Go(s.runLockWaits)
	})
	for {
		n := q.count.Load()
		if n >= s.lockWaitOpts.limit {
			return false
		}
		if q.count.CompareAndSwap(n, n+1) {
			break
		}
	}
	// The reserved slot guarantees room even if destruction stopped the worker.
	q.incoming <- w
	return true
}

func (s *session) runLockWaits() {
	q := &s.lockWaits
	pending := make([]lockWaiter, 0, s.lockWaitOpts.limit)
	var timer *time.Timer
	var tick <-chan time.Time
	var fastDelay time.Duration // zero when only slow requests remain
	var lastSlow time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		var delay time.Duration
		select {
		case <-s.lockWaitDone:
			return
		case w := <-q.incoming:
			pending = append(pending, w)
			// Do not postpone an already armed first retry during a burst.
			if fastDelay == lockRetryMin {
				continue
			}
			fastDelay = lockRetryMin
			delay = fastDelay
		case <-tick:
			now := time.Now()
			slowDue := !lastSlow.IsZero() && now.Sub(lastSlow) >= s.lockWaitOpts.slowInterval
			hasFast, hasSlow := false, false
			remaining := pending[:0]
			for _, w := range pending {
				select {
				case <-s.lockWaitDone:
					return
				default:
				}
				if w.fastDuration < s.lockWaitOpts.slowThreshold {
					// Charge the scheduled step, independent of wall time and syscall cost.
					w.fastDuration += fastDelay
				} else if !slowDue {
					remaining = append(remaining, w)
					hasSlow = true
					continue
				}
				err := s.tryFileLock(&w)
				if !ofdlock.IsConflict(err) {
					q.count.Add(^uint32(0))
					s.finishFileLock(w, err)
					continue
				}
				remaining = append(remaining, w)
				if w.fastDuration < s.lockWaitOpts.slowThreshold {
					hasFast = true
				} else {
					hasSlow = true
				}
			}
			clear(pending[len(remaining):])
			pending = remaining
			if !hasSlow {
				lastSlow = time.Time{}
			} else if lastSlow.IsZero() || slowDue {
				lastSlow = now
			}
			if hasFast {
				fastDelay = min(fastDelay*2, lockRetryMax)
				delay = fastDelay
			} else {
				fastDelay = 0
				if !hasSlow {
					tick = nil
					continue
				}
				delay = time.Until(lastSlow.Add(s.lockWaitOpts.slowInterval))
			}
		}
		if timer == nil {
			timer = time.NewTimer(delay)
		} else {
			timer.Reset(delay)
		}
		tick = timer.C
	}
}
