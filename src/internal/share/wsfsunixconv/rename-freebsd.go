//go:build freebsd

package wsfsunixconv

import (
	"wsfs-core/internal/share/wsfsprotocol"
)

var RenameFlagToUnix = map[uint32]uint32{
	// RENAME_NOREPLACE = 0x0001 (FreeBSD 15.1 sys/fcntl.h), the only
	// renameat2 flag defined there.
	wsfsprotocol.RENAME_NOREPLACE: 0x0001,
}
