//go:build !unix

package wsfs

// Lock descriptors do not exist where locks are unsupported.
func (s *session) clearLockHandles() {}

type lockWaitQueue struct{}
