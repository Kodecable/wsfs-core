package webdav

import (
	"io/fs"
	"strconv"
	"strings"
	"wsfs-core/internal/util"
)

// Metadata is a weak validator even when the wire format omits W/.
// ctime also detects many changes where a client restores mtime.
func (h *Handler) etag(fi fs.FileInfo) string {
	if fi == nil || fi.IsDir() {
		return ""
	}
	var buf [64]byte
	b := buf[:0]
	if h.emitETagWeakPrefix {
		b = append(b, 'W', '/')
	}
	b = strconv.AppendInt(append(b, '"'), fi.ModTime().UnixNano(), 16)
	b = strconv.AppendInt(append(b, '-'), fi.Size(), 16)
	if ct, ok := util.CTime(fi); ok {
		b = strconv.AppendInt(append(b, '-'), ct.UnixNano(), 16)
	}
	return string(append(b, '"'))
}

// scanETag consumes one entity-tag. Commas and ']' are legal inside the quotes.
func scanETag(s string, allowSpace bool) (tag, rest string) {
	s = strings.TrimPrefix(s, "W/")
	if len(s) < 2 || s[0] != '"' {
		return "", s
	}
	for i := 1; i < len(s); i++ {
		if s[i] == '"' {
			return s[:i+1], s[i+1:]
		}
		if s[i] < 0x20 || s[i] == 0x7f || (s[i] == ' ' && !allowSpace) {
			break
		}
	}
	return "", s
}

// Match both spellings for compatibility with DAV clients that strip W/.
func matchETags(value, current string, exists bool) (match, valid bool) {
	s := strings.Trim(value, " \t")
	if s == "*" {
		return exists, true
	}
	current = strings.TrimPrefix(current, "W/")
	for {
		s = strings.TrimLeft(s, ", \t")
		if s == "" {
			return match, valid
		}
		tag, rest := scanETag(s, false)
		if tag == "" {
			return false, false
		}
		match, valid = match || tag == current, true
		s = strings.TrimLeft(rest, " \t")
		if s != "" && s[0] != ',' {
			return false, false
		}
	}
}
