package templates

import (
	"mime"
	"net/url"
	"path/filepath"
	"strings"
)

func fileDisplayName(name string) string {
	return filepath.Base(name)
}

func fileContentType(name string) string {
	ctype := mime.TypeByExtension(filepath.Ext(name))
	if ctype != "" {
		return ctype
	}
	return "application/octet-stream"
}

// Escape the path first, preserving separators. The template then escapes
// the URI as XML text (notably '&', which is legal in a URI path).
func webdavHref(name string, dir bool) string {
	if dir && !strings.HasSuffix(name, "/") {
		name += "/"
	}
	return (&url.URL{Path: name}).EscapedPath()
}
