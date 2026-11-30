//go:build !linux && !darwin && !freebsd && !windows

package timeval

import (
	"io/fs"
)

func timesFromFileInfo(fi fs.FileInfo) Times {
	return Times{MTime: FromFileInfo(fi)}
}
