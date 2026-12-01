//go:build unix

package wsfs

import (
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

// lockHandle is one kernel description that carries the locks of one owner on
// one file. It is reference counted: a command holds a reference while it uses
// the descriptor, and the descriptor is closed only after the last reference is
// gone and the handle has been dropped. Without this, a concurrent release
// could close the descriptor between the lookup and the lock call.
type lockHandle struct {
	fd      int
	refs    int
	removed bool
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

// releaseLockHandle drops one reference and closes the descriptor when it is
// no longer used and has been dropped.
func (s *session) releaseLockHandle(key lockHandleKey, h *lockHandle) {
	s.lockHandlesMu.Lock()
	h.refs--
	closeNow := h.refs == 0 && h.removed
	s.lockHandlesMu.Unlock()
	if closeNow {
		//log.Debug().Int("Handle", h.fd).Msg("lock handle closed after last reference")
		_ = syscall.Close(h.fd)
	}
}

// dropLockHandle removes the description of an owner whose locks are gone. The
// descriptor is closed once no command holds a reference to it.
func (s *session) dropLockHandle(key lockHandleKey, h *lockHandle) {
	s.lockHandlesMu.Lock()
	closeNow := false
	if cur, ok := s.lockHandles.Load(key); ok && cur == h {
		s.lockHandles.Delete(key)
		h.removed = true
		closeNow = h.refs == 0
	}
	s.lockHandlesMu.Unlock()
	if closeNow {
		//log.Debug().Int("Handle", h.fd).Msg("lock handle dropped")
		_ = syscall.Close(h.fd)
	}
}

// clearLockHandles closes every lock description of the session.
func (s *session) clearLockHandles() {
	s.lockHandlesMu.Lock()
	var closeList []*lockHandle
	s.lockHandles.Range(func(key, value any) bool {
		s.lockHandles.Delete(key)
		h := value.(*lockHandle)
		h.removed = true
		if h.refs == 0 {
			closeList = append(closeList, h)
		}
		return true
	})
	s.lockHandlesMu.Unlock()
	for _, h := range closeList {
		_ = syscall.Close(h.fd)
	}
}

func (s *session) cmdGetFileLock(clientMark uint8, req wsfsprotocol.CmdGetFileLockStruct) {
	rsfd, ok := s.fds.Load(req.FD)
	if !ok {
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalidFD, "bad fd")
		return
	}
	sfd := int(rsfd.(sfd_t))
	if req.FileLock.Domain != wsfsprotocol.LOCK_DOMAIN_POSIX_OFD {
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
	rsfd, ok := s.fds.Load(fd)
	if !ok {
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalidFD, "bad fd")
		return
	}
	sfd := int(rsfd.(sfd_t))

	var err error
	switch lock.Domain {
	case wsfsprotocol.LOCK_DOMAIN_FLOCK:
		// flock has no byte ranges: it always covers the whole file.
		if lock.Start != 0 || lock.Size != 0 {
			s.reliableError(clientMark, wsfsprotocol.ErrorInvalid, "flock requires the whole file")
			return
		}
		err = setFlock(sfd, lock.Type, blocking)
	case wsfsprotocol.LOCK_DOMAIN_POSIX_OFD:
		key, h, herr := s.acquireLockHandle(sfd, lock.Owner)
		if herr != nil {
			s.reliableError(clientMark, ofdLockErrorCode(herr), "syscall error")
			return
		}
		err = ofdlock.SetLock(h.fd, lock, blocking)
		if err == nil && lock.Type == wsfsprotocol.FILELOCK_UNLOCK &&
			lock.Start == 0 && lock.Size == 0 {
			// Releasing the whole file releases the owner: the description is
			// not needed any more.
			s.dropLockHandle(key, h)
		}
		s.releaseLockHandle(key, h)
	default:
		s.reliableError(clientMark, wsfsprotocol.ErrorInvalid, "bad lock domain")
		return
	}

	if err != nil {
		if !ofdlock.IsConflict(err) {
			log.Debug().Err(err).Str("Op", "setlock").Uint32("FD", fd).Uint64("Owner", lock.Owner).
				Uint8("Domain", lock.Domain).Msg("lock syscall failed")
		}
		s.reliableError(clientMark, ofdLockErrorCode(err), "syscall error")
		return
	}
	s.reliableResult(clientMark, wsfsprotocol.ErrorOK, nil)
}
