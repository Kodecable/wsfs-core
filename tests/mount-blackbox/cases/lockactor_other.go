//go:build !linux

package cases

// The lock actor only exists on Linux, where the record lock semantics under
// test are implemented.
func RunLockActorFromEnv() (bool, int) {
	return false, 0
}
