//go:build unix && !linux && !freebsd

package wsfsunixconv

var RenameFlagToUnix = map[uint32]uint32{}
