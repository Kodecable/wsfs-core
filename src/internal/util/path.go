package util

import (
	"path/filepath"
	"strings"
)

// IsAbsPathValid reports whether v is a usable path below the storage root.
// Such a path must start with '/', must not contain an empty component ("//"),
// and must not contain "." or ".." components. Platform-specific reserved
// names are rejected as well.
func IsAbsPathValid(v string) bool {
	return isPathValid(v, true)
}

// IsRelPathValid reports whether v is a usable relative path. It must not
// start with '/', must not contain an empty component ("//"), and must not
// contain "." or ".." components. A trailing '/' is allowed. Platform-specific
// reserved names are rejected as well.
func IsRelPathValid(v string) bool {
	return isPathValid(v, false)
}

func isPathValid(v string, absolute bool) bool {
	if v == "" || strings.Contains(v, "//") {
		return false
	}
	if absolute {
		if v[0] != '/' {
			return false
		}
	} else if v[0] == '/' {
		return false
	}
	for _, part := range strings.Split(v, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return isPathValidOS(v)
}

// RelPathUnderRoot maps a path that names an object below root into a path
// relative to root, using '/' as the separator. A relative path is returned
// unchanged except for separator conversion. An absolute path outside root,
// or a rooted path without a volume, is rejected.
func RelPathUnderRoot(root, target string) (string, bool) {
	if target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		if strings.HasPrefix(filepath.Clean(target), string(filepath.Separator)) {
			return "", false
		}
		return filepath.ToSlash(target), true
	}
	root = filepath.Clean(root)
	if target == root {
		return "/", true
	}
	prefix := root + string(filepath.Separator)
	if !strings.HasPrefix(target, prefix) {
		return "", false
	}
	return filepath.ToSlash(strings.TrimPrefix(target, root)), true
}
