//go:build unix

package wsfs

import (
	"sync"
	"syscall"

	"wsfs-core/internal/server/wsfs/ofdlock"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/util"

	"github.com/rs/zerolog/log"
)

// lockHandleKey identifies the kernel description that carries the locks of
// one owner on one file.
type lockHandleKey struct {
	dev   uint64
	ino   uint64
	owner uint64
}

// Each command or queued waiter holds a reference. A handle stays in the
// owner map while referenced or while it may carry locks.
type lockHandle struct {
	opMu       sync.Mutex // serialize set and whole-file unlock on this description
	everLocked bool       // guarded by opMu, partial unlocks may leave other ranges
	fd         int
	refs       int
}

// acquireLockHandle returns the description of one owner, opening it on first
// use. It must be paired with releaseLockHandle.
func (s *session) acquireLockHandle(sfd int, owner uint64) (lockHandleKey, *lockHandle, error) {
	dev, ino, err := lockFileID(sfd)
	if err != nil {
		return lockHandleKey{}, nil, err
	}
	key := lockHandleKey{dev: dev, ino: ino, owner: owner}

	s.lockHandlesMu.Lock()
	defer s.lockHandlesMu.Unlock()
	if v, ok := s.lockHandles.Load(key); ok {
		h := v.(*lockHandle)
		h.refs++
		return key, h, nil
	}
	fd, err := openLockHandle(sfd)
	if err != nil {
		return lockHandleKey{}, nil, err
	}
	h := &lockHandle{fd: fd, refs: 1}
	s.lockHandles.Store(key, h)
	//log.Debug().Int("Handle", fd).Uint64("Dev", dev).Uint64("Ino", ino).Uint64("Owner", owner).Msg("lock handle opened")
	return key, h, nil
}

// borrowLockHandle returns the existing description of an owner without
// creating it. It is used by lock queries, which must run on the owner's own
// description to exclude its own locks.
func (s *session) borrowLockHandle(sfd int, owner uint64) (lockHandleKey, *lockHandle, bool) {
	dev, ino, err := lockFileID(sfd)
	if err != nil {
		return lockHandleKey{}, nil, false
	}
	key := lockHandleKey{dev: dev, ino: ino, owner: owner}
	s.lockHandlesMu.Lock()
	defer s.lockHandlesMu.Unlock()
	v, ok := s.lockHandles.Load(key)
	if !ok {
		return lockHandleKey{}, nil, false
	}
	h := v.(*lockHandle)
	h.refs++
	return key, h, true
}

// At zero refs all operations have released their references under
// lockHandlesMu, so everLocked can be read without taking opMu.
func (s *session) releaseLockHandle(key lockHandleKey, h *lockHandle) {
	s.lockHandlesMu.Lock()
	h.refs--
	closeNow := h.refs == 0 && !h.everLocked
	if closeNow {
		s.lockHandles.Delete(key)
	}
	s.lockHandlesMu.Unlock()
	if closeNow {
		_ = syscall.Close(h.fd)
	}
}

// Only called after commands and the retry worker have stopped. References
// left by abandoned waiters no longer need to keep their descriptors open.
func (s *session) clearLockHandles() {
	s.lockHandles.Range(func(key, value any) bool {
		s.lockHandles.Delete(key)
		_ = syscall.Close(value.(*lockHandle).fd)
		return true
	})
}

func (s *session) cmdGetFileLock(clientMark uint8, req wsfsprotocol.CmdGetFileLockStruct) {
	s.lockFDGuard.RLock()
	rsfd, ok := s.loadFD(req.FD)
	if !ok {
		s.lockFDGuard.RUnlock()
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalidFD, "bad fd")
		return
	}
	sfd := int(rsfd.fd)
	if req.FileLock.Domain != wsfsprotocol.LOCK_DOMAIN_POSIX_OFD {
		s.lockFDGuard.RUnlock()
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalid, "bad lock domain")
		return
	}

	// Query on the owner's own description when it exists: the kernel then
	// ignores the locks of the querying owner, which is what F_GETLK asks for.
	qfd := sfd
	key, h, borrowed := s.borrowLockHandle(sfd, req.FileLock.Owner)
	if borrowed {
		qfd = h.fd
		defer s.releaseLockHandle(key, h)
	}
	outLock, err := ofdlock.GetLock(qfd, req.FileLock)
	s.lockFDGuard.RUnlock()
	if err != nil {
		if !ofdlock.IsConflict(err) {
			log.Debug().Err(err).Str("Op", "getlock").Uint32("FD", req.FD).Msg("lock query failed")
		}
		s.reliableError(clientMark, wsfsErrCode(err), "syscall error")
		return
	}
	outLock.Owner = 0
	outLock.Domain = req.FileLock.Domain

	buf := util.NewBuffer(wsfsprotocol.MaxResponseLength)
	buf.Reset()
	if err := outLock.WriteToBuffer(buf); err != nil {
		s.reliableError(clientMark, wsfsprotocol.ErrorUnknown, "encode error")
		return
	}
	s.reliableResult(clientMark, wsfsprotocol.ErrorOK, buf.Bytes[buf.Written()-wsfsprotocol.GetFileLockInfoRequiredSize(outLock):buf.Written()])
}

func (s *session) cmdSetFileLock(clientMark uint8, req wsfsprotocol.CmdSetFileLockStruct) {
	s.cmdSetFileLockCommon(clientMark, req.FD, req.FileLock, false)
}

func (s *session) cmdSetFileLockWait(clientMark uint8, req wsfsprotocol.CmdSetFileLockWaitStruct) {
	s.cmdSetFileLockCommon(clientMark, req.FD, req.FileLock, true)
}

func (s *session) cmdSetFileLockCommon(clientMark uint8, fd uint32, lock wsfsprotocol.FileLockInfo, blocking bool) {
	w := lockWaiter{mark: clientMark, fd: fd, lock: lock}
	err := s.tryFileLock(&w)
	if blocking && lock.Type != wsfsprotocol.FILELOCK_UNLOCK && ofdlock.IsConflict(err) {
		if s.queueLockWait(w) {
			// The worker takes over the OFD reference.
			return
		}
		err = syscall.EBUSY
	}
	s.finishFileLock(w, err)
}

// Check the client FD on every attempt, but keep the same OFD description
// across retries even if the file permissions change or the owner unlocks.
func (s *session) tryFileLock(w *lockWaiter) error {
	s.lockFDGuard.RLock()
	defer s.lockFDGuard.RUnlock()
	// Both descriptor numbers can be reused after close. Compare the
	// per-open pointer retained from the first attempt.
	current, ok := s.loadFD(w.fd)
	if !ok || (w.original != nil && w.original != current) {
		return syscall.EBADF
	}
	w.original = current
	sfd := int(current.fd)
	lock := w.lock
	switch lock.Domain {
	case wsfsprotocol.LOCK_DOMAIN_FLOCK:
		if lock.Start != 0 || lock.Size != 0 {
			return syscall.EINVAL
		}
		return setFlock(sfd, lock.Type, false)
	case wsfsprotocol.LOCK_DOMAIN_POSIX_OFD:
		if w.handle == nil {
			var err error
			w.key, w.handle, err = s.acquireLockHandle(sfd, lock.Owner)
			if err != nil {
				return err
			}
		}
		return w.handle.setLock(lock)
	default:
		return syscall.EINVAL
	}
}

func (h *lockHandle) setLock(lock wsfsprotocol.FileLockInfo) error {
	h.opMu.Lock()
	defer h.opMu.Unlock()
	if err := ofdlock.SetLock(h.fd, lock, false); err != nil {
		return err
	}
	if lock.Type != wsfsprotocol.FILELOCK_UNLOCK {
		h.everLocked = true
	} else if lock.Start == 0 && lock.Size == 0 {
		h.everLocked = false
	}
	return nil
}

func (s *session) finishFileLock(w lockWaiter, err error) {
	if w.handle != nil {
		s.releaseLockHandle(w.key, w.handle)
	}
	if err != nil {
		if !ofdlock.IsConflict(err) {
			log.Debug().Err(err).Str("Op", "setlock").Uint32("FD", w.fd).Uint64("Owner", w.lock.Owner).
				Uint8("Domain", w.lock.Domain).Msg("lock syscall failed")
		}
		s.reliableError(w.mark, ofdLockErrorCode(err), "syscall error")
		return
	}
	s.reliableResult(w.mark, wsfsprotocol.ErrorOK, nil)
}
