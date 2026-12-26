//go:build !unix && !windows

package webdav

func isNoSpace(_ error) bool {
	return false
}

func isFileTooLarge(_ error) bool {
	return false
}
