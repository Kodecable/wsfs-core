//go:build !linux

package workloads

// RunSQLiteActorFromEnv is a no-op outside Linux: sqlite_contend is not
// registered there, so this process can never be one of its clients.
func RunSQLiteActorFromEnv() (bool, int) {
	return false, 0
}
