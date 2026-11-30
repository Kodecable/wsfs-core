package wsfs

// mix64 is a 64-bit finalizer (splitmix64). It is a fixed, deterministic
// function so that the identity of a file does not change across server
// restarts, unlike maphash with a random per-process seed.
func mix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

// hashDevIno derives the opaque identity a client sees for an object from the
// backend device and inode numbers. The device number is part of the input
// because one WSFS instance can expose objects from several filesystems, where
// inode numbers may repeat.
func hashDevIno(dev, ino uint64) uint64 {
	return mix64(dev ^ mix64(ino))
}
