package storage

import (
	"errors"
	"path/filepath"
	"strings"
)

var (
	ErrEmptyUsername        = errors.New("username can not be empty")
	ErrInvalidUsername      = errors.New("username contains control character")
	ErrEmptyStoragePath     = errors.New("storage path can not be empty")
	ErrStoragePathNullByte  = errors.New("storage path contains null byte")
	ErrStoragePathNotAbs    = errors.New("storage path must be absolute")
	ErrStoragePathParentRef = errors.New("storage path can not contain '..' segment")
	ErrNegativeMaxSessions  = errors.New("max sessions can not be negative")
)

func ValidateUsername(name string) error {
	if name == "" {
		return ErrEmptyUsername
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return ErrInvalidUsername
		}
	}
	return nil
}

func ValidateStoragePath(path string) error {
	if path == "" {
		return ErrEmptyStoragePath
	}
	if strings.IndexByte(path, 0) >= 0 {
		return ErrStoragePathNullByte
	}
	return nil
}

func ValidateAbsStoragePath(path string) error {
	if err := ValidateStoragePath(path); err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		return ErrStoragePathNotAbs
	}
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == filepath.Separator
	}) {
		if seg == ".." {
			return ErrStoragePathParentRef
		}
	}
	return nil
}

func ValidateMaxSessions(maxSessions int) error {
	if maxSessions < 0 {
		return ErrNegativeMaxSessions
	}
	return nil
}
