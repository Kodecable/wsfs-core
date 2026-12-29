package webdav

import (
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"
	"wsfs-core/internal/server/storage"
)

func hasConditions(hdr http.Header) bool {
	return hdr.Values("If") != nil || hdr.Values("If-Match") != nil || hdr.Values("If-Unmodified-Since") != nil || hdr.Values("If-None-Match") != nil
}

// A single If-None-Match: * can be enforced by O_EXCL without a stat.
func onlyCreate(hdr http.Header) bool {
	return hdr.Values("If") == nil && hdr.Values("If-Match") == nil && hdr.Values("If-Unmodified-Since") == nil &&
		len(hdr.Values("If-None-Match")) == 1 && strings.TrimSpace(hdr.Get("If-None-Match")) == "*"
}

func (h *Handler) checkFile(req *http.Request, st *storage.Storage, f *os.File) (int, error) {
	if !hasConditions(req.Header) {
		return 0, nil
	}
	fi, err := f.Stat()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	return h.checkConditions(req, st, fi), nil
}

func (h *Handler) checkPath(req *http.Request, st *storage.Storage) (int, error) {
	if !hasConditions(req.Header) {
		return 0, nil
	}
	fi, err := os.Stat(st.Path + req.URL.Path)
	if err != nil && !os.IsNotExist(err) {
		if os.IsPermission(err) {
			return http.StatusForbidden, nil
		}
		return http.StatusInternalServerError, err
	}
	return h.checkConditions(req, st, fi), nil
}

// HTTP preconditions refer to the request URI, including for COPY and MOVE.
// ServeContent handles If-Modified-Since and If-Range.
func (h *Handler) checkConditions(req *http.Request, st *storage.Storage, fi fs.FileInfo) int {
	hdr := req.Header
	read := req.Method == "GET" || req.Method == "HEAD"
	if hdr.Values("If-Match") != nil {
		match, ok := matchETags(strings.Join(hdr.Values("If-Match"), ","), h.etag(fi), fi != nil)
		if !ok {
			return http.StatusBadRequest
		}
		if !match {
			return http.StatusPreconditionFailed
		}
	} else if !read && fi != nil {
		// ServeContent checks If-Unmodified-Since for GET and HEAD.
		// Like ServeContent, we skip this check when If-Match is present.
		if value := hdr.Get("If-Unmodified-Since"); value != "" {
			if t, err := http.ParseTime(value); err == nil && fi.ModTime().Truncate(time.Second).After(t) {
				return http.StatusPreconditionFailed
			}
		}
	}
	// ServeContent already compares If-None-Match weakly for GET and HEAD
	// and returns 304 on a match. Other methods must return 412 instead.
	if !read && hdr.Values("If-None-Match") != nil {
		match, ok := matchETags(strings.Join(hdr.Values("If-None-Match"), ","), h.etag(fi), fi != nil)
		if !ok {
			return http.StatusBadRequest
		}
		if match {
			return http.StatusPreconditionFailed
		}
	}
	if hdr.Values("If") != nil {
		return h.checkDAVIf(req, st, fi)
	}
	return 0
}
