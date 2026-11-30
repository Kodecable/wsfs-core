//go:build linux

package unix

import (
	"context"
	"syscall"

	"wsfs-core/internal/share/wsfsprotocol"

	fusefs "github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"
)

var _ = (fusefs.NodeStatxer)((*fsNode)(nil))

// Statx answers FUSE_STATX. Without an implementation the bridge replies
// ENOSYS and the kernel falls back to getattr, which cannot report the birth
// time.
func (n *fsNode) Statx(_ context.Context, _ fusefs.FileHandle, _ uint32, _ uint32, out *fuse.StatxOut) syscall.Errno {
	fi, ok := getAttrCache(&n.attrCache)
	if !ok {
		var code uint8
		fi, code = n.fsdata.session.CmdGetAttr(n.path())
		if code != wsfsprotocol.ErrorOK {
			return errnoFromCode(code)
		}
		saveAttrCache(&n.attrCache, fi, n.fsdata.structTimeout)
	}

	var attr fuse.Attr
	attrFromFileInfo(n.path(), &attr, &fi, &n.fsdata.fsIds)

	s := &out.Statx
	s.Blksize = attr.Blksize
	s.Nlink = attr.Nlink
	s.Uid = attr.Uid
	s.Gid = attr.Gid
	s.Mode = uint16(attr.Mode)
	s.Ino = attr.Ino
	s.Size = attr.Size
	s.Blocks = attr.Blocks
	s.Atime = fuse.SxTime{Sec: attr.Atime, Nsec: attr.Atimensec}
	s.Mtime = fuse.SxTime{Sec: attr.Mtime, Nsec: attr.Mtimensec}
	s.Ctime = fuse.SxTime{Sec: attr.Ctime, Nsec: attr.Ctimensec}
	s.Mask = unix.STATX_BASIC_STATS
	if fi.Flags&wsfsprotocol.TIME_BTIME != 0 {
		s.Btime = fuse.SxTime{Sec: uint64(fi.BTime.Seconds), Nsec: uint32(fi.BTime.Nanoseconds)}
		s.Mask |= unix.STATX_BTIME
	}
	return fusefs.OK
}
