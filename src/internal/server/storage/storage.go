package storage

import (
	"path/filepath"
	"strings"
	"wsfs-core/internal/server/config"
)

type Storage struct {
	Path string // absolute, end with no '/'

	// Path with a trailing separator, precomputed for Contains so that a
	// storage at /srv/data does not contain /srv/database/secret.
	pathPrefix string
}

func NewStorage(c *config.Storage) (*Storage, error) {
	if err := ValidateStoragePath(c.Path); err != nil {
		return nil, err
	}

	absPath, err := filepath.Abs(c.Path)
	if err != nil {
		return nil, err
	}
	return newStorageFromCleanAbs(absPath), nil
}

func NewStorageFromAbsPath(path string) (*Storage, error) {
	if err := ValidateAbsStoragePath(path); err != nil {
		return nil, err
	}
	return newStorageFromCleanAbs(filepath.Clean(path)), nil
}

func newStorageFromCleanAbs(absPath string) *Storage {
	s := &Storage{
		Path: strings.TrimSuffix(absPath, "/"),
	}

	// Use the platform separator because Path comes from filepath.Abs /
	// filepath.Clean; a root storage ends up empty on Unix, where the prefix
	// is just "/".
	separator := string(filepath.Separator)
	s.pathPrefix = strings.TrimSuffix(s.Path, separator) + separator
	return s
}

// Contains reports whether hostPath, an absolute host path, is inside the
// storage. hostPath == Path counts as inside; a sibling that only shares a
// string prefix with Path, such as /srv/database for /srv/data, does not.
func (s *Storage) Contains(hostPath string) bool {
	return hostPath == s.Path || strings.HasPrefix(hostPath, s.pathPrefix)
}
