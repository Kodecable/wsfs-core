package timeval

import (
	"io/fs"
	"os"
	"time"

	"wsfs-core/internal/share/wsfsprotocol"
)

func FromTime(t time.Time) wsfsprotocol.Timespec {
	return wsfsprotocol.Timespec{
		Seconds:     t.Unix(),
		Nanoseconds: int64(t.Nanosecond()),
	}
}

func FromFileInfo(fi fs.FileInfo) wsfsprotocol.Timespec {
	return FromTime(fi.ModTime())
}

func StatFallback(path string, followSymlink bool) (fs.FileInfo, error) {
	if followSymlink {
		return os.Stat(path)
	}
	return os.Lstat(path)
}

// SetPathTimes updates the access and/or modification time of path. A nil
// timestamp leaves that value unchanged. When followSymlink is false the link
// itself is updated instead of its target.
func SetPathTimes(path string, atime, mtime *wsfsprotocol.Timespec, followSymlink bool) error {
	if atime == nil && mtime == nil {
		return nil
	}
	if atime == nil || mtime == nil {
		fi, err := StatFallback(path, followSymlink)
		if err != nil {
			return err
		}
		atime, mtime = fillMissingTimes(timesFromFileInfo(fi), atime, mtime)
	}
	return setPathTimes(path, *atime, *mtime, followSymlink)
}

// fillMissingTimes substitutes the current value of a timestamp that the
// caller wants to leave unchanged.
func fillMissingTimes(cur Times, atime, mtime *wsfsprotocol.Timespec) (*wsfsprotocol.Timespec, *wsfsprotocol.Timespec) {
	if cur.Flags&wsfsprotocol.TIME_ATIME == 0 {
		cur.ATime = cur.MTime
	}
	if atime == nil {
		atime = &cur.ATime
	}
	if mtime == nil {
		mtime = &cur.MTime
	}
	return atime, mtime
}
