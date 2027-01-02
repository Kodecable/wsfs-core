//go:build unix

package wsfsunixconv

import (
	"wsfs-core/internal/share/wsfsprotocol"

	"golang.org/x/sys/unix"
)

// OpenFlagsFromUnix removes local-only flags and rejects unknown or incomplete options.
func OpenFlagsFromUnix(in int) (uint32, bool) {
	in &^= IgnoredUnixOpenFlagBits
	var out uint32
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

	rest := in &^ unix.O_ACCMODE
	for _, option := range wsfsprotocol.OpenOptions {
		bits := OpenFlagToUnix[option]
		if bits != 0 && rest&bits == bits {
			out |= option
			rest &^= bits
		}
	}
	if rest != 0 {
		return 0, false
	}
	return out, true
}
