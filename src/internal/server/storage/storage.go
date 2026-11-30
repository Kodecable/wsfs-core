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

func NewStorage(c *config.Storage) (s *Storage, err error) {
	s = &Storage{}

	s.Path, err = filepath.Abs(c.Path)
	if err != nil {
		return
	}
	s.Path = strings.TrimSuffix(s.Path, "/")

	// Use the platform separator because Path comes from filepath.Abs; a root
	// storage ends up empty on Unix, where the prefix is just "/".
	separator := string(filepath.Separator)
	s.pathPrefix = strings.TrimSuffix(s.Path, separator) + separator

	return
}

// Contains reports whether hostPath, an absolute host path, is inside the
// storage. hostPath == Path counts as inside; a sibling that only shares a
// string prefix with Path, such as /srv/database for /srv/data, does not.
func (s *Storage) Contains(hostPath string) bool {
	return hostPath == s.Path || strings.HasPrefix(hostPath, s.pathPrefix)
}
