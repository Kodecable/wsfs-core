package webdav

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
)

const (
	walkFsBuffer = 16
)

func noSpaceOrTooLarge(err error, fallbackStatus int) (status int) {
	if isNoSpace(err) {
		return http.StatusInsufficientStorage
	} else if isFileTooLarge(err) {
		return http.StatusRequestEntityTooLarge
	}
	return fallbackStatus
}

// A protected write must still fail if another writer creates the
// destination between any earlier checks and the open.
func openDestination(name string, mode os.FileMode, overwrite bool) (*os.File, error) {
	flags := os.O_RDWR | os.O_CREATE
	if overwrite {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_EXCL
	}
	return os.OpenFile(name, flags, mode)
}

// MOVE renames a directory entry, while conditions describe its target.
// A dangling symlink can be renamed but has no current representation.
func moveSourceInfo(src string) (os.FileInfo, error) {
	fi, err := os.Stat(src)
	if os.IsNotExist(err) || isNotDir(err) {
		if entry, linkErr := os.Lstat(src); linkErr == nil && entry.Mode()&fs.ModeSymlink != 0 {
			return nil, nil
		}
	}
	return fi, err
}

func (h *Handler) remove(name string) error {
	if h.disableRecursiveOperations {
		return os.Remove(name)
	}
	return os.RemoveAll(name)
}

// moveFiles moves files and/or directories from src to dst.
//
// See section 9.9.4 for when various HTTP status codes apply.
func (h *Handler) moveFiles(src, dst string, overwrite, collection bool) (status int, err error) {
	// A collection href ends in '/', but Rename and RemoveAll must operate
	// on the directory entry itself, including when it is a symlink.
	if collection && src != "/" {
		src = strings.TrimSuffix(src, "/")
	}
	dstPath := strings.TrimSuffix(dst, "/")
	created := false
	if entry, err := os.Lstat(dstPath); err != nil {
		if !os.IsNotExist(err) {
			return http.StatusForbidden, err
		}
		// Only collections can be moved to a new collection URL.
		if dstPath != dst && !collection {
			return http.StatusForbidden, nil
		}
		created = true
	} else if !overwrite {
		return http.StatusPreconditionFailed, os.ErrExist
	} else if h.disableRecursiveOperations && (collection || entry.IsDir()) {
		return http.StatusForbidden, nil
	} else {
		if dstPath != dst && !entry.IsDir() {
			// A trailing slash must not cause an ordinary file to be replaced.
			if target, err := os.Stat(dstPath); err != nil || !target.IsDir() {
				return http.StatusForbidden, nil
			}
		}
		// Section 9.9.3 says that "If a resource exists at the destination
		// and the Overwrite header is "T", then prior to performing the move,
		// the server must perform a DELETE with "Depth: infinity" on the
		// destination resource.
		if err := h.remove(dstPath); err != nil {
			return http.StatusForbidden, err
		}
	}
	if err := os.Rename(src, dstPath); err != nil {
		return noSpaceOrTooLarge(err, http.StatusForbidden), nil
	}
	if created {
		return http.StatusCreated, nil
	}
	return http.StatusNoContent, nil
}

type walkState struct {
	maxItems int
	items    int
}

// newWalkState returns the per-request traversal state. The item limit only
// applies to Depth: infinity, where the number of visited items is unbounded.
func (h *Handler) newWalkState(depth int) *walkState {
	state := &walkState{}
	if depth == infiniteDepth {
		state.maxItems = h.maxRecursiveItems
	}
	return state
}

func hasSameFile(ancestors []os.FileInfo, info os.FileInfo) bool {
	for _, anc := range ancestors {
		if os.SameFile(anc, info) {
			return true
		}
	}
	return false
}

// copyFiles copies files and/or directories from src to dst.
//
// See section 9.8.5 for when various HTTP status codes apply.
func (h *Handler) copyFiles(src, dst string, overwrite bool, depth int, recursion int, ancestors []os.FileInfo, state *walkState) (status int, err error) {
	f, err := os.Open(src)
	if err != nil {
		return pathError(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return pathError(err)
	}
	return h.copyOpened(f, fi, dst, overwrite, depth, recursion, ancestors, state)
}

func (h *Handler) copyOpened(srcFile *os.File, srcStat os.FileInfo, dst string, overwrite bool, depth, recursion int, ancestors []os.FileInfo, state *walkState) (int, error) {
	if h.disableRecursiveOperations && srcStat.IsDir() {
		return http.StatusForbidden, nil
	}
	if srcStat.IsDir() && hasSameFile(ancestors, srcStat) {
		return http.StatusLoopDetected, errLoopDetected
	}
	// TODO: RFC 4918 section 9.8.3 warns that an infinite-depth COPY
	// of /A/ into /A/B/ can recursively copy its own destination.
	if recursion >= recursionMax {
		return http.StatusInternalServerError, errRecursionTooDeep
	}
	if state.maxItems > 0 && state.items >= state.maxItems {
		return http.StatusInternalServerError, errTooManyItems
	}
	state.items++
	recursion++
	src := srcFile.Name()
	srcPerm := srcStat.Mode() & os.ModePerm

	created := false
	if entry, err := os.Lstat(dst); err != nil {
		if os.IsNotExist(err) {
			created = true
		} else {
			return http.StatusForbidden, err
		}
	} else {
		if !overwrite {
			return http.StatusPreconditionFailed, os.ErrExist
		}
		if h.disableRecursiveOperations && entry.IsDir() {
			return http.StatusForbidden, nil
		}
		if err := h.remove(dst); err != nil && !os.IsNotExist(err) {
			return http.StatusForbidden, err
		}
	}

	if src[len(src)-1] != '/' && dst[len(dst)-1] == '/' {
		// os.OpenFile() may give you EISDIR, remove '/'
		dst = dst[:len(dst)-1]
	}

	if srcStat.IsDir() {
		if err := os.Mkdir(dst, srcPerm); err != nil {
			if os.IsNotExist(err) || isNotDir(err) {
				return http.StatusConflict, nil
			}
			if !overwrite && os.IsExist(err) {
				return http.StatusPreconditionFailed, err
			}
			return noSpaceOrTooLarge(err, http.StatusForbidden), err
		}
		if depth == infiniteDepth {
			children, err := srcFile.Readdir(-1)
			if err != nil {
				return http.StatusForbidden, err
			}
			childAncestors := append(ancestors, srcStat)
			for _, c := range children {
				name := c.Name()
				s := path.Join(src, name)
				d := path.Join(dst, name)
				cStatus, cErr := h.copyFiles(s, d, overwrite, depth, recursion, childAncestors, state)
				if cStatus >= 400 {
					// TODO: MultiStatus.
					return cStatus, cErr
				}
			}
		}

	} else {
		dstFile, err := openDestination(dst, srcPerm, overwrite)
		if err != nil {
			if !overwrite && os.IsExist(err) {
				return http.StatusPreconditionFailed, err
			}
			if os.IsNotExist(err) || isNotDir(err) {
				return http.StatusConflict, nil
			}
			return noSpaceOrTooLarge(err, http.StatusForbidden), err

		}

		_, copyErr := io.Copy(dstFile, srcFile)
		closeErr := dstFile.Close()
		if err = cmp.Or(copyErr, closeErr); err != nil {
			return noSpaceOrTooLarge(err, http.StatusInternalServerError), err
		}
	}

	if created {
		return http.StatusCreated, nil
	}
	return http.StatusNoContent, nil
}

// isValidXMLText reports whether s can be represented losslessly as XML 1.0
// character data (valid UTF-8 and only XML 1.0 Char code points).
// Non-UTF-8 filenames (and disallowed control characters) cannot be mapped
// losslessly or portably into XML text nodes such as <D:displayname>, so
// PROPFIND rejects them with 403 while still allowing direct access via GET
// and other methods.
func isValidXMLText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == 0x09 || r == 0x0A || r == 0x0D ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF) {
			continue
		}
		return false
	}
	return true
}

// walkFS traverses filesystem fs starting at name up to depth levels.
//
// Allowed values for depth are 0, 1 or infiniteDepth. Each visited node
// gets one callback, including any error opening or first reading a directory.
// Later read failures are returned without repeating the callback.
func walkFS(depth int, base, path_ string, info os.FileInfo, recursion int, ancestors []os.FileInfo, state *walkState, walkFn filepath.WalkFunc) error {
	// This implementation is based on Walk's code in the standard path/filepath package.
	if state.maxItems > 0 && state.items >= state.maxItems {
		_ = walkFn(path_, info, errTooManyItems)
		return errTooManyItems
	}
	state.items++

	if !isValidXMLText(path_) {
		return walkFn(path_, info, errInvalidXMLName)
	}
	if depth == 0 || !info.IsDir() {
		return walkFn(path_, info, nil)
	}
	if hasSameFile(ancestors, info) {
		return walkFn(path_, info, errLoopDetected)
	}
	if recursion >= recursionMax {
		return walkFn(path_, info, errRecursionTooDeep)
	}

	fullpath := path.Join(base, path_)
	// Read directory names.
	f, err := os.OpenFile(fullpath, os.O_RDONLY, 0)
	if err != nil {
		return walkFn(path_, info, err)
	}
	defer f.Close()

	childAncestors := append(ancestors, info)

	// Delay the directory response until the first read. Once streamed,
	// its href cannot be reported again (RFC 4918 section 14.24).
	for first := true; ; first = false {
		fileInfos, err := f.Readdir(walkFsBuffer)
		if err != nil && !errors.Is(err, io.EOF) {
			if first {
				return walkFn(path_, info, err)
			}
			return err
		}
		if first {
			if err := walkFn(path_, info, nil); err != nil {
				return err
			}
		}

		for _, fi := range fileInfos {
			passfi := fi
			if fi.Mode()&fs.ModeSymlink != 0 {
				if realfi, err := os.Stat(path.Join(fullpath, fi.Name())); err == nil {
					passfi = realfi
				} else {
					log.Warn().Err(err).Str("Path", path.Join(fullpath, fi.Name())).Msg("follow symlink failed")
				}
			}
			childPath := path.Join(path_, fi.Name())
			if err := walkFS(depth-1, base, childPath, passfi, recursion+1, childAncestors, state, walkFn); err != nil {
				if errors.Is(err, errTooManyItems) {
					return err
				}
				log.Warn().Err(err).Str("Path", childPath).Msg("Incomplete directory listing")
			}
		}

		if errors.Is(err, io.EOF) {
			return nil
		}

	}
}
