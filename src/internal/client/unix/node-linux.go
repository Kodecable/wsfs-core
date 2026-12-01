//go:build linux

package unix

import (
	"context"
	"os"
	"strconv"
	"strings"
	"syscall"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/share/wsfsprotocol/lockstate"
	"wsfs-core/internal/share/wsfsunixconv"

	fusefs "github.com/hanwen/go-fuse/v3/fs"
	"github.com/hanwen/go-fuse/v3/fuse"
	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

var _ = (fusefs.NodeIoctler)((*fsNode)(nil))

func (*fsNode) Ioctl(_ context.Context, _ fusefs.FileHandle, cmd uint32, _ uint64, _ []byte, _ []byte) (int32, syscall.Errno) {
	switch cmd {
	case unix.FICLONE, unix.FICLONERANGE:
		return 0, syscall.ENOTSUP
	default:
		return 0, syscall.ENOTTY
	}
}

func fileLockToProtocol(fileLock *fuse.FileLock) (wsfsprotocol.FileLockInfo, bool) {
	lockType, ok := wsfsunixconv.LockTypeFromUnix[int16(fileLock.Typ)]
	if !ok {
		return wsfsprotocol.FileLockInfo{}, false
	}
	lockLength := uint64(0)
	if fileLock.End != (1<<63)-1 {
		lockLength = fileLock.End - fileLock.Start + 1
	}
	return wsfsprotocol.FileLockInfo{Start: fileLock.Start, Size: lockLength, Type: lockType}, true
}

func wholeFileLockToProtocol(fileLock *fuse.FileLock) (wsfsprotocol.FileLockInfo, bool) {
	lockType, ok := wsfsunixconv.LockTypeFromUnix[int16(fileLock.Typ)]
	if !ok {
		return wsfsprotocol.FileLockInfo{}, false
	}
	return wsfsprotocol.FileLockInfo{
		Type:   lockType,
		Whence: wsfsprotocol.WHENCE_SET,
		Start:  0,
		Size:   0,
	}, true
}

func fileLockFromProtocol(dst *fuse.FileLock, fileLock wsfsprotocol.FileLockInfo) bool {
	lockType, ok := wsfsunixconv.LockTypeToUnix[fileLock.Type]
	if !ok {
		return false
	}
	dst.Start = fileLock.Start
	if fileLock.Size == 0 {
		dst.End = (1 << 63) - 1
	} else {
		dst.End = fileLock.Start + fileLock.Size - 1
	}
	dst.Typ = uint32(lockType)
	dst.Pid = 0
	return true
}

func markNoLock(out *fuse.FileLock) {
	*out = fuse.FileLock{Typ: uint32(syscall.F_UNLCK)}
}

// lockRangeOf converts a protocol range into an exclusive end.
func lockRangeOf(lock wsfsprotocol.FileLockInfo) (start, end uint64) {
	if lock.Size == 0 {
		return lock.Start, ^uint64(0)
	}
	return lock.Start, lock.Start + lock.Size
}

// callerPid returns the process id of the FUSE caller. The request header
// carries the id of the thread that issued the syscall, while a POSIX lock
// owner is a process and F_GETLK must report a process id: the mount asks the
// kernel for the thread group of that thread.
func callerPid(ctx context.Context) uint32 {
	caller, ok := fuse.FromContext(ctx)
	if !ok {
		return 0
	}
	return processID(caller.Pid)
}

// processID resolves a thread id to its thread group id. The mapping is not
// cached: thread ids are reused once they wrap around, and a cached entry
// could then name a thread of another process. The caller thread is still
// blocked in the fcntl call while the mount handles the request, so its entry
// is present; one small procfs read per successful lock set costs far less
// than the round trip to the server.
func processID(tid uint32) uint32 {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(int(tid)) + "/status")
	if err != nil {
		return tid
	}
	for _, line := range strings.Split(string(raw), "\n") {
		rest, ok := strings.CutPrefix(line, "Tgid:")
		if !ok {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 32); err == nil {
			return uint32(n)
		}
		return tid
	}
	return tid
}

// flushLockOwner returns the owner token of the closing process that the
// kernel reports with FLUSH.
func flushLockOwner(ctx context.Context) (uint64, bool) {
	call, ok := fuse.CallFromContext(ctx)
	if !ok {
		return 0, false
	}
	var in fuse.FlushIn
	if !fuse.Input(call, &in) {
		return 0, false
	}
	return in.LockOwner, true
}

func (n *fsNode) lockTracker() *lockstate.Tracker {
	n.lockMu.Lock()
	defer n.lockMu.Unlock()
	if n.tracker == nil {
		n.tracker = lockstate.New()
	}
	return n.tracker
}

func (n *fsNode) noteOwner(fd uint32, owner uint64) {
	n.lockMu.Lock()
	defer n.lockMu.Unlock()
	if n.ownersByFD == nil {
		n.ownersByFD = make(map[uint32]map[uint64]struct{})
	}
	owners := n.ownersByFD[fd]
	if owners == nil {
		owners = make(map[uint64]struct{})
		n.ownersByFD[fd] = owners
	}
	owners[owner] = struct{}{}
}

func (n *fsNode) forgetOwner(fd uint32, owner uint64) {
	n.lockMu.Lock()
	defer n.lockMu.Unlock()
	if owners := n.ownersByFD[fd]; owners != nil {
		delete(owners, owner)
		if len(owners) == 0 {
			delete(n.ownersByFD, fd)
		}
	}
}

func (n *fsNode) takeOwners(fd uint32) []uint64 {
	n.lockMu.Lock()
	defer n.lockMu.Unlock()
	owners := n.ownersByFD[fd]
	delete(n.ownersByFD, fd)
	out := make([]uint64, 0, len(owners))
	for owner := range owners {
		out = append(out, owner)
	}
	return out
}

// releaseOwner unlocks every range of an owner in the record domain. It is
// best effort: when the connection is gone the server releases the locks with
// the session.
func (n *fsNode) releaseOwner(fd uint32, owner uint64) {
	lock := wsfsprotocol.FileLockInfo{
		Type:   wsfsprotocol.FILELOCK_UNLOCK,
		Whence: wsfsprotocol.WHENCE_SET,
		Owner:  owner,
		Domain: wsfsprotocol.LOCK_DOMAIN_POSIX_OFD,
	}
	_ = n.fsdata.session.CmdSetFileLock(fd, lock)
	n.forgetOwner(fd, owner)
	n.lockTracker().Release(owner)
}

// releaseFlushedOwner applies the POSIX rule that closing any descriptor
// releases every record lock of the closing process on the file.
func (n *fsNode) releaseFlushedOwner(ctx context.Context, f fusefs.FileHandle) {
	fd, ok := f.(uint32)
	if !ok {
		return
	}
	owner, ok := flushLockOwner(ctx)
	if !ok || owner == 0 {
		return
	}
	// The server only holds record locks for owners this mount recorded, so a
	// process that never took one costs no round trip on close.
	if !n.lockTracker().HasOwner(owner) {
		return
	}
	n.releaseOwner(fd, owner)
}

// releaseClosedFD releases the record owners of a descriptor that is about to
// be closed. flock locks need no explicit release: the server holds them on
// this descriptor and the following CmdClose drops them.
func (n *fsNode) releaseClosedFD(f fusefs.FileHandle) {
	fd, ok := f.(uint32)
	if !ok {
		return
	}
	for _, owner := range n.takeOwners(fd) {
		n.releaseOwner(fd, owner)
	}
}

func (n *fsNode) noteLock(ctx context.Context, fd uint32, owner uint64, lock wsfsprotocol.FileLockInfo) {
	start, end := lockRangeOf(lock)
	n.lockTracker().Apply(owner, callerPid(ctx), lock.Type, start, end)
	n.noteOwner(fd, owner)
}

var _ = (fusefs.NodeGetlker)((*fsNode)(nil))

func (n *fsNode) Getlk(ctx context.Context, f fusefs.FileHandle, owner uint64, lk *fuse.FileLock, flags uint32, out *fuse.FileLock) syscall.Errno {
	fd, ok := f.(uint32)
	if !ok {
		return syscall.EBADF
	}
	if flags&fuse.FUSE_LK_FLOCK != 0 {
		// flock has no query operation.
		return syscall.EINVAL
	}
	wsfsLock, ok := fileLockToProtocol(lk)
	if !ok {
		return syscall.EINVAL
	}
	wsfsLock.Owner = owner
	wsfsLock.Domain = wsfsprotocol.LOCK_DOMAIN_POSIX_OFD

	outLk, code := n.fsdata.session.CmdGetFileLock(fd, wsfsLock)
	if code != wsfsprotocol.ErrorOK {
		if code != wsfsprotocol.ErrorLockConflict {
			log.Debug().Uint8("Code", code).Uint32("FD", fd).Uint64("Owner", owner).Msg("get lock failed")
		}
		return errnoFromCode(code)
	}
	if !fileLockFromProtocol(out, outLk) {
		return syscall.EINVAL
	}
	start, end := lockRangeOf(outLk)
	if pid, ok := n.lockTracker().Match(outLk.Type, start, end); ok {
		out.Pid = pid
	}
	return 0
}

var _ = (fusefs.NodeSetlker)((*fsNode)(nil))

func (n *fsNode) Setlk(ctx context.Context, f fusefs.FileHandle, owner uint64, lk *fuse.FileLock, flags uint32) syscall.Errno {
	return n.setFileLock(ctx, f, owner, lk, flags, false)
}

var _ = (fusefs.NodeSetlkwer)((*fsNode)(nil))

func (n *fsNode) Setlkw(ctx context.Context, f fusefs.FileHandle, owner uint64, lk *fuse.FileLock, flags uint32) syscall.Errno {
	return n.setFileLock(ctx, f, owner, lk, flags, true)
}

func (n *fsNode) setFileLock(ctx context.Context, f fusefs.FileHandle, owner uint64, lk *fuse.FileLock, flags uint32, blocking bool) syscall.Errno {
	fd, ok := f.(uint32)
	if !ok {
		return syscall.EBADF
	}

	if flags&fuse.FUSE_LK_FLOCK != 0 {
		wsfsLock, ok := wholeFileLockToProtocol(lk)
		if !ok {
			return syscall.EINVAL
		}
		wsfsLock.Owner = owner
		wsfsLock.Domain = wsfsprotocol.LOCK_DOMAIN_FLOCK
		if blocking {
			return errnoFromCode(n.fsdata.session.CmdSetFileLockWait(fd, wsfsLock))
		}
		return errnoFromCode(n.fsdata.session.CmdSetFileLock(fd, wsfsLock))
	}

	wsfsLock, ok := fileLockToProtocol(lk)
	if !ok {
		return syscall.EINVAL
	}
	wsfsLock.Owner = owner
	wsfsLock.Domain = wsfsprotocol.LOCK_DOMAIN_POSIX_OFD

	var code uint8
	if blocking {
		code = n.fsdata.session.CmdSetFileLockWait(fd, wsfsLock)
	} else {
		code = n.fsdata.session.CmdSetFileLock(fd, wsfsLock)
	}
	if code != wsfsprotocol.ErrorOK && code != wsfsprotocol.ErrorLockConflict {
		log.Debug().Uint8("Code", code).Uint32("FD", fd).Uint64("Owner", owner).
			Uint8("Type", wsfsLock.Type).Uint64("Start", wsfsLock.Start).Uint64("Size", wsfsLock.Size).
			Bool("Blocking", blocking).Msg("set lock failed")
	}
	if code == wsfsprotocol.ErrorOK {
		n.noteLock(ctx, fd, owner, wsfsLock)
	}
	return errnoFromCode(code)
}
