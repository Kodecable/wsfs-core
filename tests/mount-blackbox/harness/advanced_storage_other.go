//go:build !linux

package harness

import "errors"

func newAdvancedStorage(string, string) (advancedStorage, error) {
	return nil, errors.New("--advanced is currently supported only on Linux")
}
