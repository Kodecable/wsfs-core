//go:build unix

package unix

import (
	"sync/atomic"
	"time"
)

// Each miss installs a unique snapshot before starting its RPC. Only that
// caller writes value, and readers must observe ready before reading it.
// Invalidation and newer requests detach the snapshot. Its owner can never
// put it back, even if it completes last.
type snapshot[T any] struct {
	ready    atomic.Bool
	expireAt time.Time
	value    T
}

type cache[T any] struct {
	ptr atomic.Pointer[snapshot[T]]
}

func (s *snapshot[T]) valid() bool {
	return s != nil && s.ready.Load() && time.Now().Before(s.expireAt)
}

func (c *cache[T]) load() *snapshot[T] {
	if s := c.ptr.Load(); s.valid() {
		return s
	}
	return nil
}

// acquire returns a hit or a private fill token. Concurrent misses do not
// wait for one another. The last successful registration owns the cache.
// A zero timeout bypasses both the cache and the allocation.
func (c *cache[T]) acquire(ttl time.Duration) (*snapshot[T], bool) {
	if ttl <= 0 {
		return nil, false
	}
	var pending *snapshot[T]
	for {
		prev := c.ptr.Load()
		if prev.valid() {
			return prev, true
		}
		if pending == nil {
			pending = &snapshot[T]{expireAt: time.Now().Add(ttl)}
		}
		if c.ptr.CompareAndSwap(prev, pending) {
			return pending, false
		}
	}
}

func (c *cache[T]) publish(s *snapshot[T], value T) {
	if s != nil && c.ptr.Load() == s {
		s.value = value
		s.ready.Store(true)
	}
}

func (c *cache[T]) discard(s *snapshot[T]) {
	if s != nil {
		c.ptr.CompareAndSwap(s, nil)
	}
}

func (c *cache[T]) invalidate() {
	c.ptr.Store(nil)
}

// seed initializes an unpublished child node from its parent's snapshot.
func (c *cache[T]) seed(value T, expireAt time.Time) {
	s := &snapshot[T]{value: value, expireAt: expireAt}
	s.ready.Store(true)
	c.ptr.Store(s)
}
