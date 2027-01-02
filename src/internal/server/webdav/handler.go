package webdav

import (
	"cmp"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"wsfs-core/internal/server/config"
	internalerror "wsfs-core/internal/server/internalError"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/webdav/templates"
	"wsfs-core/internal/util"

	"github.com/rs/zerolog/log"
)

var (
	errNoDestinationHeader      = errors.New("webdav: no destination header")
	errDestinationHostDifferent = errors.New("webdav: destination host different")
	errDestinationIsRoot        = errors.New("webdav: destination is storage root")
	errDestinationEqualsSource  = errors.New("webdav: destination equals source")
	errInvalidDepth             = errors.New("webdav: invalid depth")
	errInvalidDestination       = errors.New("webdav: invalid destination")
	errRecursionTooDeep         = errors.New("webdav: recursion too deep")
	errLoopDetected             = errors.New("webdav: loop detected")
	errTooManyItems             = errors.New("webdav: too many items")
	errInvalidXMLName           = errors.New("webdav: name cannot be represented in XML")
)

const (
	recursionMax     = 256
	recursionMaxItem = 81920

	finiteDepthError = `<?xml version="1.0" encoding="utf-8" ?>
<D:error xmlns:D="DAV:"><D:propfind-finite-depth/></D:error>
`

	sabredavPartialUpdateContentType = "application/x-sabredav-partialupdate"
)

type Handler struct {
	enableWebui                bool
	allowPropfindInfDepth      bool
	disableRecursiveOperations bool
	contentTypeProbe           config.ContentTypeProbe
	emitETagWeakPrefix         bool
	errorHandler               internalerror.ErrorHandler
	// maxRecursiveItems caps the number of items visited by a single
	// Depth: infinity PROPFIND or COPY. Zero means unlimited.
	maxRecursiveItems int
}

func NewHandler(c config.Webdav, errorHandler internalerror.ErrorHandler) (h *Handler, err error) {
	mode, err := resolveContentTypeProbe(c)
	if err != nil {
		return nil, err
	}
	h = &Handler{
		enableWebui:                c.Webui.Enable,
		allowPropfindInfDepth:      c.AllowPropfindInfDepth,
		disableRecursiveOperations: c.DisableRecursiveOperations,
		contentTypeProbe:           mode,
		emitETagWeakPrefix:         c.EmitETagWeakPrefix,
		errorHandler:               errorHandler,
		maxRecursiveItems:          recursionMaxItem,
	}
	return
}

func (h *Handler) ServeHTTP(rsp http.ResponseWriter, req *http.Request, user *storage.User) {
	status := http.StatusNotImplemented
	var err error

	if user.ReadOnly {
		switch req.Method {
		case "OPTIONS":
			status, err = h.handleOptions(rsp, req, user)
		case "GET", "HEAD":
			status, err = h.handleGetHead(rsp, req, user.Storage)
		case "PROPFIND":
			status, err = h.handlePropfind(rsp, req, user.Storage)
		case "PROPPATCH", "COPY", "MOVE", "MKCOL", "PATCH", "PUT", "DELETE":
			status = http.StatusForbidden
		}
	} else {
		switch req.Method {
		case "OPTIONS":
			status, err = h.handleOptions(rsp, req, user)
		case "GET", "HEAD":
			status, err = h.handleGetHead(rsp, req, user.Storage)
		case "DELETE":
			status, err = h.handleDelete(rsp, req, user.Storage)
		case "PUT":
			status, err = h.handlePut(rsp, req, user.Storage)
		case "PATCH":
			status, err = h.handlePatch(rsp, req, user.Storage)
		case "MKCOL":
			status, err = h.handleMkcol(rsp, req, user.Storage)
		case "COPY", "MOVE":
			status, err = h.handleCopyMove(rsp, req, user.Storage)
		case "PROPFIND":
			status, err = h.handlePropfind(rsp, req, user.Storage)
		case "PROPPATCH":
			// a little magic
			status, err = h.handlePropfind(rsp, req, user.Storage)
		}
	}

	if err != nil {
		log.Warn().Err(err).Msg("webdav error")
	}

	if status == http.StatusMethodNotAllowed {
		// RFC 9110 section 10.2.1 requires Allow even if the resource vanished.
		h.setAllow(rsp, req, user)
	}
	if status != 0 {
		rsp.WriteHeader(status)
	}
}

func (h *Handler) setAllow(rsp http.ResponseWriter, req *http.Request, user *storage.User) (int, error) {
	path := user.Storage.Path + req.URL.Path
	var allow string
	if fi, err := os.Stat(path); err == nil {
		if fi.IsDir() {
			allow = "OPTIONS, PROPFIND"
			if !user.ReadOnly {
				allow += ", DELETE, PROPPATCH"
				if !h.disableRecursiveOperations {
					allow += ", COPY"
				}
				allow += ", MOVE"
			}
			if h.enableWebui && strings.HasSuffix(req.URL.Path, "/") {
				allow += ", GET, HEAD"
			}
		} else {
			allow = "OPTIONS, GET, HEAD, PROPFIND"
			if !user.ReadOnly {
				allow += ", DELETE, PROPPATCH, COPY, MOVE, PUT, PATCH"
				rsp.Header().Set("Accept-Patch", sabredavPartialUpdateContentType)
			}
		}
	} else if os.IsNotExist(err) {
		// Some platforms report a missing path even for a non-directory
		// ancestor. Only advertise creation under an existing collection.
		if req.URL.Path != "/" {
			if status, err := checkParent(path); status != 0 {
				rsp.Header().Set("Allow", "")
				if status == http.StatusConflict {
					return http.StatusNotFound, nil
				}
				return status, err
			}
		}
		allow = "OPTIONS"
		if !user.ReadOnly {
			if !strings.HasSuffix(req.URL.Path, "/") {
				allow += ", PUT"
			}
			allow += ", MKCOL"
		}
	} else {
		rsp.Header().Set("Allow", "")
		return pathError(err)
	}
	rsp.Header().Set("Allow", allow)
	return 0, nil
}

func (h *Handler) handleOptions(rsp http.ResponseWriter, req *http.Request, user *storage.User) (int, error) {
	// RFC 9110 section 13.2.1 requires ignoring HTTP conditions on OPTIONS.
	// It does not cover WebDAV If. We also ignore If like most implementations
	// surveyed in readme.md (SabreDAV is the exception).
	if status, err := h.setAllow(rsp, req, user); status != 0 {
		return status, err
	}
	// http://www.webdav.org/specs/rfc4918.html#dav.compliance.classes
	// https://sabre.io/dav/http-patch/
	rsp.Header().Set("DAV", "1, sabredav-partialupdate")
	// http://msdn.microsoft.com/en-au/library/cc250217.aspx
	rsp.Header().Set("MS-Author-Via", "DAV")
	return http.StatusOK, nil
}

func (h *Handler) handleGetHead(rsp http.ResponseWriter, req *http.Request, st *storage.Storage) (status int, err error) {
	path := st.Path + req.URL.Path

	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		// for show error through webui
		if os.IsNotExist(err) || isNotDir(err) {
			h.errorHandler.ServeError(rsp, req, internalerror.ErrInternalNotFound)
		} else if os.IsPermission(err) {
			h.errorHandler.ServeError(rsp, req, internalerror.ErrInternalForbidden)
		} else {
			h.errorHandler.ServeError(rsp, req, internalerror.Wrap(err))
		}
		return 0, nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if fi.IsDir() {
		return http.StatusMethodNotAllowed, nil
	}

	if status := h.checkConditions(req, st, fi); status != 0 {
		return status, nil
	}
	rsp.Header().Set("ETag", h.etag(fi))
	// If-Match already passed our compatibility comparison. Preserve its
	// precedence over If-Unmodified-Since when ServeContent checks again.
	if req.Header.Values("If-Match") != nil || len(req.Header.Values("If-None-Match")) > 1 {
		req = req.Clone(req.Context())
		if req.Header.Values("If-Match") != nil {
			req.Header.Set("If-Match", "*")
		}
		if values := req.Header.Values("If-None-Match"); len(values) > 1 {
			req.Header.Set("If-None-Match", strings.Join(values, ","))
		}
	}

	if uq := req.URL.Query(); uq.Has("download") {
		dqtext := uq.Get("download")

		// mime.FormatMediaType serializes media-type parameters according to
		// RFC 2045 and RFC 2616. Its non-ASCII encoding follows RFC 2231,
		// which extends RFC 2045. RFC 5987 profiles that extension for HTTP.
		// RFC 6266 specifies the RFC 5987 encoding for Content-Disposition's
		// filename* parameter; Therefore, mime.FormatMediaType uses an
		// equivalent encoding for Content-Disposition.

		if dqtext == "false" || dqtext == "0" {
			rsp.Header().Set("Content-Disposition", "inline")
		} else {
			rsp.Header().Set("Content-Disposition", mime.FormatMediaType(
				"attachment",
				map[string]string{
					"filename": filepath.Base(path),
				},
			))
		}
	}

	// In all mode ServeContent handles both extension lookup and sniffing.
	if h.contentTypeProbe != config.ContentTypeProbeAll {
		rsp.Header().Set("Content-Type", h.fileContentType(path, f))
		rsp.Header().Set("X-Content-Type-Options", "nosniff")
	}

	// ServeContent will deal HEAD normatively
	http.ServeContent(rsp, req, path, fi.ModTime(), f)
	return 0, nil
}

func (h *Handler) handleDelete(_ http.ResponseWriter, req *http.Request, st *storage.Storage) (status int, err error) {
	path := st.Path + req.URL.Path

	// TODO: return MultiStatus where appropriate.

	// "godoc os RemoveAll" says that "If the path does not exist, RemoveAll
	// returns nil (no error)." WebDAV semantics are that it should return a
	// "404 Not Found". We therefore have to Stat before we RemoveAll.
	fi, err := os.Stat(path)
	if err != nil {
		return pathError(err)
	}
	if status := h.checkConditions(req, st, fi); status != 0 {
		return status, nil
	}
	if err := h.remove(path); err != nil {
		// os.Remove reports a non-empty directory as fs.ErrExist.
		if os.IsPermission(err) || (h.disableRecursiveOperations && errors.Is(err, os.ErrExist)) {
			return http.StatusForbidden, nil
		}
		return http.StatusInternalServerError, err
	}
	return http.StatusNoContent, nil
}

func (h *Handler) handlePut(rsp http.ResponseWriter, req *http.Request, st *storage.Storage) (int, error) {
	if strings.HasSuffix(req.URL.Path, "/") {
		if req.URL.Path != "/" {
			if status, err := checkParent(st.Path + req.URL.Path); status != 0 {
				return status, err
			}
		}
		return http.StatusMethodNotAllowed, nil
	}
	ranges := req.Header.Values("Content-Range")
	if len(ranges) > 1 {
		return http.StatusBadRequest, nil
	}
	partial := len(ranges) == 1
	var off writeOffset
	if partial {
		// Apache mod_dav partial PUT.
		var err error
		off, err = parseContentRange(ranges[0])
		if err != nil {
			return http.StatusBadRequest, nil
		}
	}

	f, status, err := h.openPut(req, st, partial)
	if f == nil {
		return status, err
	}
	if partial {
		if _, err := f.Seek(off.offset, off.whence); err != nil {
			_ = f.Close()
			return noSpaceOrTooLarge(err, http.StatusInternalServerError), err
		}
	}
	return h.writeBody(rsp, req, f, status)
}

// Open existing files without truncation until all conditions have passed.
// When the target is absent, create it exclusively after checking conditions.
func (h *Handler) openPut(req *http.Request, st *storage.Storage, partial bool) (*os.File, int, error) {
	path := st.Path + req.URL.Path
	conditional := hasConditions(req.Header)
	var f *os.File
	var err error
	switch {
	case !conditional:
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
		if os.IsExist(err) {
			flags := os.O_WRONLY
			if !partial {
				flags |= os.O_TRUNC
			}
			f, err = os.OpenFile(path, flags, 0)
			if err == nil {
				return f, http.StatusNoContent, nil
			}
		}
	case onlyCreate(req.Header):
		f, err = openDestination(path, 0666, false)
	default:
		f, err = os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			if status, checkErr := h.checkFile(req, st, f); status != 0 {
				_ = f.Close()
				return nil, status, checkErr
			}
			if !partial {
				if err = f.Truncate(0); err != nil {
					_ = f.Close()
					return nil, noSpaceOrTooLarge(err, http.StatusInternalServerError), err
				}
			}
			return f, http.StatusNoContent, nil
		} else if os.IsNotExist(err) {
			if status, err := checkParent(path); status != 0 {
				return nil, status, err
			}
			if status := h.checkConditions(req, st, nil); status != 0 {
				return nil, status, nil
			}
			f, err = openDestination(path, 0666, false)
		}
	}
	if err == nil {
		return f, http.StatusCreated, nil
	}
	switch {
	case os.IsExist(err):
		// An exclusive create can also collide with a collection, where
		// PUT is disallowed regardless of If-None-Match.
		if fi, statErr := os.Stat(path); statErr == nil && fi.IsDir() {
			return nil, http.StatusMethodNotAllowed, nil
		}
		return nil, http.StatusPreconditionFailed, nil
	case os.IsPermission(err):
		return nil, http.StatusForbidden, nil
	case os.IsNotExist(err) || isNotDir(err):
		return nil, http.StatusConflict, nil
	default:
		return nil, noSpaceOrTooLarge(err, http.StatusMethodNotAllowed), nil
	}
}

func (h *Handler) writeBody(rsp http.ResponseWriter, req *http.Request, f *os.File, status int) (int, error) {
	_, err := io.Copy(f, req.Body)
	var fi os.FileInfo
	if err == nil {
		fi, err = f.Stat()
	}
	if err = cmp.Or(err, f.Close()); err != nil {
		return noSpaceOrTooLarge(err, http.StatusInternalServerError), err
	}
	rsp.Header().Set("ETag", h.etag(fi))
	return status, nil
}

// follow https://sabre.io/dav/http-patch/
func (h *Handler) handlePatch(rsp http.ResponseWriter, req *http.Request, st *storage.Storage) (status int, err error) {
	path := st.Path + req.URL.Path

	if !strings.EqualFold(req.Header.Get("Content-Type"), sabredavPartialUpdateContentType) {
		rsp.Header().Set("Accept-Patch", sabredavPartialUpdateContentType)
		return http.StatusUnsupportedMediaType, nil
	}

	updateRanges := req.Header.Values("X-Update-Range")
	if len(updateRanges) != 1 {
		return http.StatusBadRequest, nil
	}

	off, err := parseUpdateRange(updateRanges[0])
	if err != nil {
		if errors.Is(err, errUnsatisfiedRange) {
			return http.StatusRequestedRangeNotSatisfiable, nil
		}
		return http.StatusBadRequest, nil
	}

	f, err := os.OpenFile(path, os.O_WRONLY, 0666)
	if err != nil {
		if os.IsNotExist(err) || isNotDir(err) {
			return http.StatusNotFound, nil
		} else if os.IsPermission(err) {
			return http.StatusForbidden, nil
		} else {
			return http.StatusMethodNotAllowed, nil
		}
	}

	if status, err := h.checkFile(req, st, f); status != 0 {
		_ = f.Close()
		return status, err
	}
	if _, seekErr := f.Seek(off.offset, off.whence); seekErr != nil {
		_ = f.Close()
		if off.whence == io.SeekEnd && off.offset < 0 {
			return http.StatusRequestedRangeNotSatisfiable, nil
		}
		return noSpaceOrTooLarge(seekErr, http.StatusInternalServerError), seekErr
	}

	return h.writeBody(rsp, req, f, http.StatusOK)
}

func (h *Handler) handleMkcol(_ http.ResponseWriter, req *http.Request, st *storage.Storage) (status int, err error) {
	if req.URL.Path == "/" {
		return http.StatusMethodNotAllowed, nil
	}
	// MKCOL /file/ collides with /file even when it is a regular file.
	path := st.Path + strings.TrimSuffix(req.URL.Path, "/")

	if req.ContentLength > 0 {
		return http.StatusUnsupportedMediaType, nil
	}
	if hasConditions(req.Header) {
		if _, err := os.Lstat(path); err == nil {
			return http.StatusMethodNotAllowed, nil
		} else if isNotDir(err) {
			return http.StatusConflict, nil
		} else if !os.IsNotExist(err) {
			return pathError(err)
		}
		if status, err := checkParent(path); status != 0 {
			return status, err
		}
		if status := h.checkConditions(req, st, nil); status != 0 {
			return status, nil
		}
	}
	if err := os.Mkdir(path, 0777); err != nil {
		if os.IsPermission(err) {
			return http.StatusForbidden, nil
		} else if os.IsNotExist(err) || isNotDir(err) {
			return http.StatusConflict, nil
		}
		return noSpaceOrTooLarge(err, http.StatusMethodNotAllowed), nil
	}
	return http.StatusCreated, nil
}

func (h *Handler) handleCopyMove(_ http.ResponseWriter, req *http.Request, st *storage.Storage) (status int, err error) {
	var src, dst string
	src, dst, err = getPathAndDest(st, req)

	switch err {
	case nil:
		// pass
	case errDestinationEqualsSource, errDestinationIsRoot:
		return http.StatusForbidden, nil
	case errNoDestinationHeader, errInvalidDestination:
		return http.StatusBadRequest, nil
	case errDestinationHostDifferent:
		// Copy to another host? It may be abused. We currently do not support this.
		return http.StatusBadGateway, nil
	default:
		return http.StatusInternalServerError, err
	}

	depth := infiniteDepth
	if hdr := req.Header.Get("Depth"); hdr != "" {
		depth = parseDepth(hdr)
		if depth != infiniteDepth && !(req.Method == "COPY" && depth == 0) {
			return http.StatusBadRequest, errInvalidDepth
		}
	}

	// Ordinary failures precede conditions (RFC 9110 section 13.2.1).
	// In particular, check the source before MOVE removes an existing destination.
	var fi os.FileInfo
	var f *os.File
	if req.Method == "COPY" {
		f, err = os.Open(src)
		if err != nil {
			return pathError(err)
		}
		defer f.Close()
		fi, err = f.Stat()
	} else {
		fi, err = moveSourceInfo(src)
	}
	if err != nil {
		return pathError(err)
	}
	if status, err := checkParent(dst); status != 0 {
		return status, err
	}
	if status := h.checkConditions(req, st, fi); status != 0 {
		return status, nil
	}

	overwrite := req.Header.Get("Overwrite") != "F"
	if req.Method == "COPY" {
		return h.copyOpened(f, fi, dst, overwrite, depth, 0, nil, h.newWalkState(depth))
	}
	return h.moveFiles(src, dst, overwrite, fi != nil && fi.IsDir())
}

func pathError(err error) (int, error) {
	if os.IsNotExist(err) || isNotDir(err) {
		return http.StatusNotFound, nil
	}
	if os.IsPermission(err) {
		return http.StatusForbidden, nil
	}
	return http.StatusInternalServerError, err
}

func checkParent(name string) (int, error) {
	fi, err := os.Stat(filepath.Dir(filepath.Clean(name)))
	if os.IsNotExist(err) || isNotDir(err) || (err == nil && !fi.IsDir()) {
		return http.StatusConflict, nil
	}
	if err != nil {
		return pathError(err)
	}
	return 0, nil
}

func (h *Handler) handlePropfind(rsp http.ResponseWriter, req *http.Request, st *storage.Storage) (status int, err error) {
	path := st.Path + req.URL.Path
	targetIsRoot := false
	if req.URL.Path == "" || req.URL.Path == "/" {
		targetIsRoot = true
	}

	fi, err := os.Stat(path)
	if err != nil {
		return pathError(err)
	}

	depth := infiniteDepth
	if req.Method == "PROPFIND" {
		if hdr := req.Header.Get("Depth"); hdr != "" {
			depth = parseDepth(hdr)
			if depth == invalidDepth {
				return http.StatusBadRequest, errInvalidDepth
			}
		}
	} else {
		depth = 0
	}

	if depth == infiniteDepth && !h.allowPropfindInfDepth {
		rsp.Header().Set("Content-Type", "application/xml; charset=utf-8")
		rsp.WriteHeader(http.StatusForbidden)
		io.WriteString(rsp, finiteDepthError)
		return
	}

	if status := h.checkConditions(req, st, fi); status != 0 {
		return status, nil
	}
	rsp.Header().Set("Content-Type", "application/xml; charset=utf-8")
	rsp.WriteHeader(http.StatusMultiStatus)
	templates.WritePropfindBegin(rsp)
	walkErr := walkFS(depth, st.Path, req.URL.Path, fi, 0, nil, h.newWalkState(depth), func(reqPath string, info os.FileInfo, err error) error {
		if err != nil {
			status := "HTTP/1.1 500 Internal Server Error"
			if os.IsNotExist(err) || isNotDir(err) {
				status = "HTTP/1.1 404 Not Found"
			} else if os.IsPermission(err) || errors.Is(err, errInvalidXMLName) {
				status = "HTTP/1.1 403 Forbidden"
			} else if errors.Is(err, errLoopDetected) {
				status = "HTTP/1.1 508 Loop Detected"
				log.Warn().Err(err).Str("Path", reqPath).Msg("Walk error")
			} else {
				log.Warn().Err(err).Str("Path", reqPath).Msg("Walk error")
			}
			templates.WritePropfindItemBadResponse(rsp, reqPath, info != nil && info.IsDir(), status)
			return nil
		}
		totalBytes, availBytes := uint64(0), uint64(0)
		if targetIsRoot && (reqPath == "/" || reqPath == "") {
			total, _, avail, err := util.FsSize(filepath.Join(st.Path, reqPath))
			if err != nil {
				log.Warn().Err(err).Str("Path", reqPath).Msg("Unable to get fs size")
			} else {
				totalBytes = total
				availBytes = avail
				if totalBytes < availBytes {
					totalBytes = availBytes
				}
			}
		}
		var contentType string
		if !info.IsDir() {
			contentType = h.fileContentType(reqPath, nil)
		}
		templates.WritePropfindItemOKResponse(rsp, reqPath, info, h.etag(info), contentType, totalBytes, availBytes)
		return nil
	})
	templates.WritePropfindEnd(rsp)

	return 0, walkErr
}
