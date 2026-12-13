//go:build unix

package unix

import (
	"context"
	"hash/maphash"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"wsfs-core/internal/client/session"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/internal/share/wsfsprotocol/lockstate"
	"wsfs-core/internal/share/wsfsunixconv"
	"wsfs-core/internal/util"

	fusefs "github.com/hanwen/go-fuse/v3/fs"
	"github.com/hanwen/go-fuse/v3/fuse"
	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

// logCommandFailure records a failed WSFS command at debug level. It makes a
// failing syscall visible in the mount log instead of only as an errno.
func logCommandFailure(op string, code uint8) {
	if code != wsfsprotocol.ErrorOK {
		log.Debug().Str("Op", op).Uint8("Code", code).Msg("WSFS command failed")
	}
}

type fsNode struct {
	fusefs.Inode

	fsdata    *fileSystem
	dirCache  cache[[]session.DirItem]
	dataCache cache[[]byte]
	attrCache cache[wsfsprotocol.FileInfo]

	// Record lock bookkeeping. The server owns the locks; the mount keeps the
	// ranges only to fill in F_GETLK owner PIDs and to release the owners of a
	// closed descriptor.
	lockMu     sync.Mutex
	tracker    *lockstate.Tracker
	ownersByFD map[uint32]map[uint64]struct{}
}

func (n *fsNode) invalidateAttr() {
	n.attrCache.invalidate()
	// The parent's directory cache holds the attributes and the existence
	// results captured by the last listing. A lookup served from it after a
	// local mutation would hand the kernel the state from before the mutation
	// (or a negative result for a file that now exists), so drop it as well.
	if _, parent := n.Parent(); parent != nil {
		if parentNode, ok := parent.Operations().(*fsNode); ok {
			parentNode.dirCache.invalidate()
		}
	}
}

func (n *fsNode) path() string {
	return "/" + n.Path(n.Root())
}

var _ = (fusefs.NodeStatfser)((*fsNode)(nil))

func (n *fsNode) Statfs(_ context.Context, out *fuse.StatfsOut) syscall.Errno {
	fsi, code := n.fsdata.session.CmdFsStat(n.path())
	if code != wsfsprotocol.ErrorOK {
		return errnoFromCode(code)
	}

	out.Frsize = fsBlockSize
	out.Bsize = fsBlockSize
	out.Blocks = fsi.Total / fsBlockSize
	out.Bfree = fsi.Free / fsBlockSize
	out.Bavail = fsi.Available / fsBlockSize
	out.NameLen = fsFileNameLen
	out.Files = 0
	out.Ffree = 0
	return fusefs.OK
}

func wsfsFileModeToFuseMode(mode uint32) (r uint32) {
	r = mode & 0o777

	if mode&uint32(os.ModeSetuid) != 0 {
		r |= syscall.S_ISUID
	}
	if mode&uint32(os.ModeSetgid) != 0 {
		r |= syscall.S_ISGID
	}
	if mode&uint32(os.ModeSticky) != 0 {
		r |= syscall.S_ISVTX
	}

	if mode&uint32(os.ModeDir) != 0 {
		r |= syscall.S_IFDIR
	} else if mode&uint32(os.ModeSymlink) != 0 {
		r |= syscall.S_IFLNK
	} else if mode&(uint32(os.ModeDevice)|
		uint32(os.ModeNamedPipe)|
		uint32(os.ModeSocket)) != 0 {
		return r & ^uint32(0o777)
	} else {
		r |= syscall.S_IFREG
	}

	return
}

func wsfsFileModeFromFuseMode(mode uint32) (r uint32) {
	r = mode & 0o777

	if mode&syscall.S_ISUID != 0 {
		r |= uint32(os.ModeSetuid)
	}
	if mode&syscall.S_ISGID != 0 {
		r |= uint32(os.ModeSetgid)
	}
	if mode&syscall.S_ISVTX != 0 {
		r |= uint32(os.ModeSticky)
	}

	if mode&syscall.S_IFDIR != 0 {
		r |= uint32(os.ModeDir)
	} else if mode&syscall.S_IFLNK != 0 {
		r |= uint32(os.ModeSymlink)
	}

	return
}

func attrFromFileInfo(path string, attr *fuse.Attr, fi *wsfsprotocol.FileInfo, fsIds *util.FsIds) {
	// Prefer the server-provided identity: it is derived from the backend
	// inode and stays the same when the file is renamed, which keeps the
	// kernel's dentry valid across revalidation lookups. Servers that cannot
	// report one fall back to a path hash, which is only stable within this
	// mount.
	attr.Ino = fi.InoHash
	if attr.Ino == 0 {
		attr.Ino = maphash.String(inodeHashSeed, path)
	}
	attr.Size = fi.Size

	// atime and ctime are pass-through values when the server reports them;
	// otherwise clients keep the previous behaviour of using mtime.
	atime, ctime := fi.MTime, fi.MTime
	if fi.Flags&wsfsprotocol.TIME_ATIME != 0 {
		atime = fi.ATime
	}
	if fi.Flags&wsfsprotocol.TIME_CTIME != 0 {
		ctime = fi.CTime
	}
	attr.Atime = uint64(atime.Seconds)
	attr.Ctime = uint64(ctime.Seconds)
	attr.Mtime = uint64(fi.MTime.Seconds)
	attr.Atimensec = uint32(atime.Nanoseconds)
	attr.Ctimensec = uint32(ctime.Nanoseconds)
	attr.Mtimensec = uint32(fi.MTime.Nanoseconds)
	attr.Mode = wsfsFileModeToFuseMode(fi.Mode)
	// A zero link count is meaningful: the file is open but no longer linked.
	attr.Nlink = fi.NLink
	attr.Blksize = fsBlockSize

	attr.Blocks = uint64(fi.Size / 512)
	if fi.Size%512 != 0 {
		attr.Blocks += 1
	}

	switch fi.Flags & wsfsprotocol.OWNER_MASK {
	case wsfsprotocol.OWNER_NN:
		attr.Uid = fsIds.OtherUid
		attr.Gid = fsIds.OtherGid
	case wsfsprotocol.OWNER_NG:
		attr.Uid = fsIds.OtherUid
		attr.Gid = fsIds.Gid
	case wsfsprotocol.OWNER_UN:
		attr.Uid = fsIds.Uid
		attr.Gid = fsIds.OtherGid
	case wsfsprotocol.OWNER_UG:
		attr.Uid = fsIds.Uid
		attr.Gid = fsIds.Gid
	}
}

// genFromFileInfo derives the StableAttr generation from the birth time when
// the server reports one: a deleted object whose inode number is reused gets a
// different generation, so the kernel cannot mistake it for the old object.
func genFromFileInfo(fi *wsfsprotocol.FileInfo) uint64 {
	if fi.Flags&wsfsprotocol.TIME_BTIME == 0 {
		return 1
	}
	gen := uint64(fi.BTime.Seconds) ^ uint64(fi.BTime.Nanoseconds)<<32
	if gen == 0 {
		return 1
	}
	return gen
}

func idFromStat(attr *fuse.Attr, fi *wsfsprotocol.FileInfo) fusefs.StableAttr {
	return fusefs.StableAttr{
		Mode: attr.Mode,
		Ino:  attr.Ino,
		Gen:  genFromFileInfo(fi),
	}
}

var _ = (fusefs.NodeLookuper)((*fsNode)(nil))

func (n *fsNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fusefs.Inode, syscall.Errno) {
	p := filepath.Join(n.path(), name)

	var fi wsfsprotocol.FileInfo
	var item *session.DirItem
	parent := n.dirCache.load()
	if parent != nil {
		item = lookupDirItem(parent.value, name)
		if item != nil {
			item.WaitPrefetch()
		}
		// Waiting may cross a local mutation or the snapshot deadline.
		if ttl := time.Until(parent.expireAt); ttl > 0 && n.dirCache.ptr.Load() == parent {
			out.SetAttrTimeout(ttl)
			out.SetEntryTimeout(ttl)
			if item == nil {
				return nil, syscall.ENOENT
			}
			fi = item.FI
		} else {
			item = nil
		}
	}
	if item == nil {
		var code uint8
		fi, code = n.fsdata.session.CmdGetAttr(p)
		if code != wsfsprotocol.ErrorOK {
			return nil, errnoFromCode(code)
		}
	}
	attrFromFileInfo(p, &out.Attr, &fi, &n.fsdata.fsIds)

	node := n.fsdata.NewNode()
	childNode := node.(*fsNode)
	if item != nil {
		if item.Child != nil {
			childNode.dirCache.seed(item.Child, parent.expireAt)
		} else if item.Data != nil {
			childNode.dataCache.seed(item.Data, parent.expireAt)
			childNode.attrCache.seed(fi, parent.expireAt)
		}
	}

	ch := n.NewInode(ctx, node, idFromStat(&out.Attr, &fi))
	if ch == nil {
		log.Error().Str("Path", p).Msg("NewInode returned nil in Lookup")
		return nil, syscall.EIO
	}
	return ch, fusefs.OK
}

var _ = (fusefs.NodeMkdirer)((*fsNode)(nil))

func (n *fsNode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fusefs.Inode, syscall.Errno) {
	code := n.fsdata.session.CmdMkdir(filepath.Join(n.path(), name), mode)
	n.dirCache.invalidate()
	if code != wsfsprotocol.ErrorOK {
		return nil, errnoFromCode(code)
	}

	return n.Lookup(ctx, name, out) // TODO: handle lookup error
}

var _ = (fusefs.NodeRmdirer)((*fsNode)(nil))

func (n *fsNode) Rmdir(_ context.Context, name string) syscall.Errno {
	code := n.fsdata.session.CmdRmDir(filepath.Join(n.path(), name))
	n.dirCache.invalidate()
	return errnoFromCode(code)
}

var _ = (fusefs.NodeUnlinker)((*fsNode)(nil))

func (n *fsNode) Unlink(_ context.Context, name string) syscall.Errno {
	code := n.fsdata.session.CmdRemove(filepath.Join(n.path(), name))
	n.dirCache.invalidate()
	logCommandFailure("unlink", code)
	return errnoFromCode(code)
}

var _ = (fusefs.NodeRenamer)((*fsNode)(nil))

func (n *fsNode) Rename(_ context.Context, name string, newParent fusefs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	p1 := filepath.Join(n.path(), name)
	p2 := filepath.Join("/"+newParent.EmbeddedInode().Path(nil), newName)

	if flags & ^wsfsunixconv.AcceptedUnixRenameFlags != 0 {
		return syscall.ENOTSUP
	}

	var wsfsFlags uint32 = 0
	for unixFlag, wsfsFlag := range wsfsunixconv.RenameFlagFromUnix {
		if flags&unixFlag != 0 {
			wsfsFlags |= wsfsFlag
		}
	}

	code := n.fsdata.session.CmdRename(p1, p2, wsfsFlags)
	n.dirCache.invalidate()
	if dest, ok := newParent.(*fsNode); ok && dest != n {
		dest.dirCache.invalidate()
	}
	logCommandFailure("rename", code)
	return errnoFromCode(code)
}

func OpenFlagFromSys(in int) (out uint32, ok bool) {
	in &= ^wsfsunixconv.IgnoredUnixOpenFlagBits
	if in & ^wsfsunixconv.AcceptdUnixOpenFlagBits != 0 {
		return 0, false
	}

	switch in & unix.O_ACCMODE {
	case unix.O_RDONLY:
		out |= wsfsprotocol.O_RDONLY
	case unix.O_WRONLY:
		out |= wsfsprotocol.O_WRONLY
	case unix.O_RDWR:
		out |= wsfsprotocol.O_RDWR
	default:
		return 0, false
	}

	for unixFlag, wsfsFlag := range wsfsunixconv.OpenFlagFromUnix {
		if unixFlag&unix.O_ACCMODE != 0 {
			continue
		}
		if in&unixFlag != 0 {
			out |= wsfsFlag
		}
	}
	return out, true
}

// openFlagErrno maps a rejected open(2) flag set to the errno the caller
// expects. An access mode that sets both O_WRONLY and O_RDWR (the value 3) is
// an invalid argument; anything else is a valid set this client cannot carry.
func openFlagErrno(flags uint32) syscall.Errno {
	if flags&uint32(unix.O_ACCMODE) == uint32(unix.O_ACCMODE) {
		return syscall.EINVAL
	}
	return syscall.ENOTSUP
}

var _ = (fusefs.NodeCreater)((*fsNode)(nil))

func (n *fsNode) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (inode *fusefs.Inode, fh fusefs.FileHandle, fuseFlags uint32, errno syscall.Errno) {
	fuseFlags = n.openFuseFlags()
	p := filepath.Join(n.path(), name)

	wsfsFlag, ok := OpenFlagFromSys(int(flags))
	if !ok {
		log.Debug().Uint32("Flags", flags).Msg("Unsupported create flags")
		return nil, nil, 0, openFlagErrno(flags)
	}

	fd, code := n.fsdata.session.CmdOpen(p, wsfsFlag|wsfsprotocol.O_CREAT, mode)
	n.dirCache.invalidate()
	logCommandFailure("create", code)
	if code != wsfsprotocol.ErrorOK {
		return nil, nil, 0, errnoFromCode(code)
	}

	in, err := n.Lookup(ctx, name, out)
	if err != syscall.Errno(0) {
		n.fsdata.session.CmdClose(fd)
		return nil, nil, fuseFlags, err
	}

	return in, fd, fuseFlags, 0
}

var _ = (fusefs.NodeSymlinker)((*fsNode)(nil))

func (n *fsNode) Symlink(ctx context.Context, target, name string, out *fuse.EntryOut) (*fusefs.Inode, syscall.Errno) {
	rel, ok := util.RelPathUnderRoot(n.fsdata.mountpoint, target)
	if !ok {
		return nil, syscall.EACCES
	}

	p := filepath.Join(n.path(), name)
	code := n.fsdata.session.CmdSymLink(rel, p)
	n.dirCache.invalidate()
	if code != wsfsprotocol.ErrorOK {
		return nil, errnoFromCode(code)
	}

	return n.Lookup(ctx, name, out)
}

var _ = (fusefs.NodeLinker)((*fsNode)(nil))

func (n *fsNode) Link(_ context.Context, _ fusefs.InodeEmbedder, _ string, _ *fuse.EntryOut) (*fusefs.Inode, syscall.Errno) {
	return nil, syscall.ENOTSUP
}

var _ = (fusefs.NodeReadlinker)((*fsNode)(nil))

func (n *fsNode) Readlink(_ context.Context) ([]byte, syscall.Errno) {
	p := n.path()

	path, code := n.fsdata.session.CmdReadLink(p)
	if code != wsfsprotocol.ErrorOK {
		return nil, errnoFromCode(code)
	}
	return []byte(filepath.Join(n.fsdata.mountpoint, strings.TrimPrefix(path, "/"))), fusefs.OK
}

var _ = (fusefs.NodeOpener)((*fsNode)(nil))

func (n *fsNode) Open(_ context.Context, flags uint32) (fh fusefs.FileHandle, fuseFlags uint32, errno syscall.Errno) {
	fuseFlags = n.openFuseFlags()
	if flags == uint32(os.O_RDONLY) {
		if data := n.dataCache.load(); data != nil {
			// Reads served from the memory cache do not update atime. Only
			// reads that reach the server let the backing filesystem update
			// it, which keeps cached reads cheap; modern systems care little
			// about atime.
			return data, fuseFlags, fusefs.OK
		}
	}
	//log.Debug().Str("Path", n.path()).Msg("Open")

	wsfsFlag, ok := OpenFlagFromSys(int(flags))
	if !ok {
		log.Debug().Uint32("Flags", flags).Msg("Unsupported open flags")
		return nil, 0, openFlagErrno(flags)
	}

	fd, code := n.fsdata.session.CmdOpen(n.path(), wsfsFlag, 0o644)
	logCommandFailure("open", code)
	return fd, fuseFlags, errnoFromCode(code)
}

// openFuseFlags returns the FUSE open flags for a new file handle. In no-cache
// mode data IO bypasses the kernel page cache, so an application sees changes
// made through the server or another mount immediately.
func (n *fsNode) openFuseFlags() uint32 {
	if n.fsdata.directIO {
		return fuse.FOPEN_DIRECT_IO
	}
	return 0
}

var _ = (fusefs.NodeOpendirer)((*fsNode)(nil))

func (n *fsNode) Opendir(_ context.Context) syscall.Errno {
	return fusefs.OK
}

var _ = (fusefs.NodeReaddirer)((*fsNode)(nil))

func (n *fsNode) Readdir(_ context.Context) (fusefs.DirStream, syscall.Errno) {
	s, hit := n.dirCache.acquire(n.fsdata.structTimeout)
	if hit {
		return &dirListStream{items: s.value}, fusefs.OK
	}

	path := n.path()
	if path[len(path)-1] != '/' {
		path = path + "/"
	}

	//log.Debug().Str("Path", n.path()).Msg("Read dir")

	items, code := n.fsdata.session.CmdReadDirPlus(path)
	if code != wsfsprotocol.ErrorOK {
		items, code = n.fsdata.session.CmdReadDir(path)
		if code != wsfsprotocol.ErrorOK {
			n.dirCache.discard(s)
			return nil, errnoFromCode(code)
		}
	}
	n.dirCache.publish(s, items)
	return &dirListStream{items: items}, fusefs.OK
}

var _ = (fusefs.NodeGetattrer)((*fsNode)(nil))

func (n *fsNode) Getattr(_ context.Context, f fusefs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	p := n.path()

	if f != nil {
		// fstat: the path may already be gone after unlink, so ask the server
		// by descriptor. The path-oriented attribute cache must not be used
		// here; it can hold a link count from before the unlink. Handles this
		// client does not own (go-fuse's directory stream handle) fall back to
		// the path below.
		if fd, ok := f.(uint32); ok {
			fi, code := n.fsdata.session.CmdGetAttrByFD(fd)
			if code != wsfsprotocol.ErrorOK {
				logCommandFailure("getattr", code)
				return errnoFromCode(code)
			}
			attrFromFileInfo(p, &out.Attr, &fi, &n.fsdata.fsIds)
			return fusefs.OK
		}
	}

	fi, code := n.pathAttr(p)
	if code != wsfsprotocol.ErrorOK {
		logCommandFailure("getattr", code)
		return errnoFromCode(code)
	}
	attrFromFileInfo(p, &out.Attr, &fi, &n.fsdata.fsIds)
	return fusefs.OK
}

func (n *fsNode) pathAttr(path string) (wsfsprotocol.FileInfo, uint8) {
	s, hit := n.attrCache.acquire(n.fsdata.structTimeout)
	if hit {
		return s.value, wsfsprotocol.ErrorOK
	}
	fi, code := n.fsdata.session.CmdGetAttr(path)
	if code != wsfsprotocol.ErrorOK {
		n.attrCache.discard(s)
		return fi, code
	}
	n.attrCache.publish(s, fi)
	return fi, code
}

var _ = (fusefs.NodeReader)((*fsNode)(nil))

func (n *fsNode) Read(_ context.Context, f fusefs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if data, ok := f.(*snapshot[[]byte]); ok {
		// Open pins the snapshot even after invalidation or expiry.
		if off < 0 {
			return nil, syscall.EINVAL
		}
		if off >= int64(len(data.value)) {
			return fuse.ReadResultData(nil), fusefs.OK
		}
		buf := data.value[off:]
		return fuse.ReadResultData(buf[:min(len(buf), len(dest))]), fusefs.OK
	}
	fd, ok := f.(uint32)
	if !ok {
		return nil, syscall.EBADF
	}
	readed, code := n.fsdata.session.CmdReadAt(fd, uint64(off), dest)
	logCommandFailure("read", code)
	if code != wsfsprotocol.ErrorOK {
		return nil, errnoFromCode(code)
	}

	return fuse.ReadResultData(dest[:readed]), fusefs.OK
}

var _ = (fusefs.NodeWriter)((*fsNode)(nil))

func (n *fsNode) Write(_ context.Context, f fusefs.FileHandle, data []byte, off int64) (written uint32, errno syscall.Errno) {
	fd, ok := f.(uint32)
	if !ok {
		return 0, syscall.EINVAL
	}
	count, code := n.fsdata.session.CmdWriteAt(fd, uint64(off), data)
	n.dataCache.invalidate()
	n.invalidateAttr()
	logCommandFailure("write", code)
	if code != wsfsprotocol.ErrorOK {
		return 0, errnoFromCode(code)
	}

	return uint32(count), fusefs.OK
}

var _ = (fusefs.NodeFlusher)((*fsNode)(nil))

func (n *fsNode) Flush(ctx context.Context, f fusefs.FileHandle) syscall.Errno {
	n.releaseFlushedOwner(ctx, f)
	n.dataCache.invalidate()
	n.invalidateAttr()
	return fusefs.OK
}

var _ = (fusefs.NodeReleaser)((*fsNode)(nil))

func (n *fsNode) Release(_ context.Context, f fusefs.FileHandle) syscall.Errno {
	if f == nil {
		return fusefs.OK
	}

	fd, ok := f.(uint32)
	if !ok {
		return fusefs.OK
	}
	n.releaseClosedFD(f)
	_ = n.fsdata.session.CmdClose(fd) // ignore error
	return fusefs.OK
}

var _ = (fusefs.NodeFsyncer)((*fsNode)(nil))

func (n *fsNode) Fsync(_ context.Context, f fusefs.FileHandle, flags uint32) syscall.Errno {
	if f == nil {
		return fusefs.OK
	}
	// fsync on a directory arrives with the directory stream handle; there is
	// no server descriptor to sync. The server persists directory changes when
	// it makes them, so report success.
	fd, ok := f.(uint32)
	if !ok {
		return fusefs.OK
	}

	n.dataCache.invalidate()
	n.invalidateAttr()

	code := n.fsdata.session.CmdSync(fd)
	logCommandFailure("fsync", code)
	return errnoFromCode(code)
}

var _ = (fusefs.NodeLseeker)((*fsNode)(nil))

func (n *fsNode) Lseek(_ context.Context, f fusefs.FileHandle, Off uint64, whence uint32) (uint64, syscall.Errno) {
	fd, ok := f.(uint32)
	if !ok {
		return 0, fusefs.OK
	}

	wsfsWhence, ok := wsfsunixconv.WhenceFromUnix[int(whence)]
	if !ok {
		return 0, syscall.ENOTSUP
	}

	off, code := n.fsdata.session.CmdSeek(fd, wsfsWhence, int64(Off))
	return off, errnoFromCode(code)
}

var _ = (fusefs.NodeAllocater)((*fsNode)(nil))

func (n *fsNode) Allocate(_ context.Context, f fusefs.FileHandle, off uint64, size uint64, mode uint32) syscall.Errno {
	fd, ok := f.(uint32)
	if !ok {
		return syscall.EBADF
	}
	code := n.fsdata.session.CmdAllocate(fd, mode, off, size)
	n.dataCache.invalidate()
	n.invalidateAttr()
	return errnoFromCode(code)
}

var _ = (fusefs.NodeCopyFileRanger)((*fsNode)(nil))

func (n *fsNode) CopyFileRange(_ context.Context, fhIn fusefs.FileHandle, offIn uint64, out *fusefs.Inode, fhOut fusefs.FileHandle, offOut uint64, len uint64, flags uint64) (uint32, syscall.Errno) {
	srcFD, srcOK := fhIn.(uint32)
	dstFD, dstOK := fhOut.(uint32)
	if flags != 0 || !srcOK || !dstOK {
		return 0, syscall.ENOTSUP
	}
	n.dataCache.invalidate()
	n.invalidateAttr()
	copyed, code := n.fsdata.session.CmdCopyFileRange(srcFD, dstFD, offIn, offOut, len)

	// A copy that reached the destination changes its attributes and data. The
	// kernel drops its own page cache for the copied range, but this mount also
	// caches attributes and directory entries for --struct-timeout, so they are
	// refreshed here like for any other local mutation.
	if copyed > 0 && out != nil {
		if dest, ok := out.Operations().(*fsNode); ok {
			dest.dataCache.invalidate()
			dest.invalidateAttr()
		}
	}

	return uint32(copyed), errnoFromCode(code)
}

func ownerFlags(setUID bool, uid uint32, setGID bool, gid uint32,
	origUid, origGid uint32, fsIds util.FsIds, allowOtherOwner bool,
) wsfsprotocol.FileInfoFlags {
	var flags wsfsprotocol.FileInfoFlags

	if setUID {
		if uid == fsIds.Uid || !allowOtherOwner {
			flags |= wsfsprotocol.OWNER_UN
		}
	} else if origUid == fsIds.Uid {
		flags |= wsfsprotocol.OWNER_UN
	}

	if setGID {
		if gid == fsIds.Gid || !allowOtherOwner {
			flags |= wsfsprotocol.OWNER_NG
		}
	} else if origGid == fsIds.Gid {
		flags |= wsfsprotocol.OWNER_NG
	}

	return flags
}

var _ = (fusefs.NodeSetattrer)((*fsNode)(nil))

func (n *fsNode) Setattr(ctx context.Context, f fusefs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	var flag uint8
	var fi wsfsprotocol.FileInfo
	var orig fuse.AttrOut

	if n.Mode()&syscall.S_IFMT == syscall.S_IFLNK {
		// The kernel only sends SETATTR for a symbolic link inode when the
		// caller asked not to follow it (lchown, utimensat with
		// AT_SYMLINK_NOFOLLOW).
		flag |= wsfsprotocol.SETATTR_NOFOLLOW
	}

	err := n.Getattr(ctx, f, &orig)
	if err != fusefs.OK {
		return err
	}

	if m, ok := in.GetMode(); ok {
		flag |= wsfsprotocol.SETATTR_MODE
		fi.Mode = wsfsFileModeFromFuseMode(m)
	}

	flag |= wsfsprotocol.SETATTR_OWNER
	uid, setUID := in.GetUID()
	gid, setGID := in.GetGID()
	fi.Flags |= ownerFlags(setUID, uid, setGID, gid,
		orig.Uid, orig.Gid, n.fsdata.fsIds, n.fsdata.allowOtherOwner)

	if atime, ok := in.GetATime(); ok {
		flag |= wsfsprotocol.SETATTR_ATIME
		fi.ATime = wsfsprotocol.Timespec{
			Seconds:     atime.Unix(),
			Nanoseconds: int64(atime.Nanosecond()),
		}
	}
	if mtime, ok := in.GetMTime(); ok {
		flag |= wsfsprotocol.SETATTR_MTIME
		fi.MTime = wsfsprotocol.Timespec{
			Seconds:     mtime.Unix(),
			Nanoseconds: int64(mtime.Nanosecond()),
		}
	}

	if size, ok := in.GetSize(); ok {
		flag |= wsfsprotocol.SETATTR_SIZE
		fi.Size = size
	}

	var code uint8
	if fd, ok := f.(uint32); ok {
		code = n.fsdata.session.CmdSetAttrByFD(fd, flag, fi)
	} else {
		code = n.fsdata.session.CmdSetAttr(n.path(), flag, fi)
	}
	if code != wsfsprotocol.ErrorOK {
		return errnoFromCode(code)
	}
	n.dataCache.invalidate()
	n.invalidateAttr()
	// Report the new attributes back to the kernel; the bridge does not
	// request them on its own.
	return n.Getattr(ctx, f, out)
}

var _ = (fusefs.NodeMknoder)((*fsNode)(nil))

func (n *fsNode) Mknod(_ context.Context, _ string, _ uint32, _ uint32, _ *fuse.EntryOut) (*fusefs.Inode, syscall.Errno) {
	return nil, syscall.ENOTSUP
}
