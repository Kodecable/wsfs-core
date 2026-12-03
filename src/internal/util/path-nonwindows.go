//go:build !windows

package util

func isPathValidOS(string) bool {
	return true
}
