//go:build !unix

package wsfs

import "io/fs"

// The backend does not expose inode numbers; clients fall back to their own
// path-derived identity.
func fileNLink(fi fs.FileInfo) uint32 {
	return 1
}

func fileInoHash(fi fs.FileInfo) uint64 {
	return 0
}
