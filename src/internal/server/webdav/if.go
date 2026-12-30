package webdav

import (
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/util"
)

func (h *Handler) checkDAVIf(req *http.Request, st *storage.Storage, fi fs.FileInfo) int {
	values := req.Header.Values("If")
	if len(values) != 1 {
		return http.StatusBadRequest
	}
	return evaluateDAVIf(values[0], req.Host, req.URL.Path, func(path string) (string, int) {
		if path == req.URL.Path {
			return h.etag(fi), 0
		}
		info, err := os.Stat(st.Path + path)
		if err != nil && !os.IsNotExist(err) && !isNotDir(err) {
			if os.IsPermission(err) {
				return "", http.StatusForbidden
			}
			return "", http.StatusInternalServerError
		}
		return h.etag(info), 0
	})
}

// RFC 4918 section 10.4. Untagged lists apply to the request URI. Each
// resource tag changes the target of the following lists, never the request.
func evaluateDAVIf(value, host, path string, lookup func(string) (string, int)) int {
	p := ifParser{strings.TrimSpace(value)}
	tagged := strings.HasPrefix(p.s, "<")
	anyMatch := false
	for {
		if tagged {
			u := p.uri()
			if u == nil || u.User != nil || u.Fragment != "" || !util.IsAbsPathValid(u.Path) ||
				(u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") ||
				(u.Host != "" && !strings.EqualFold(u.Host, host)) {
				return http.StatusBadRequest
			}
			path = u.Path
		}
		if !strings.HasPrefix(p.s, "(") {
			return http.StatusBadRequest
		}
		current, status := lookup(path)
		if status != 0 {
			return status
		}
		for p.take("(") {
			match, ok := p.list(strings.TrimPrefix(current, "W/"))
			if !ok {
				return http.StatusBadRequest
			}
			anyMatch = anyMatch || match
		}
		if !tagged || p.s == "" {
			break
		}
	}
	if p.s != "" {
		return http.StatusBadRequest
	}
	if !anyMatch {
		return http.StatusPreconditionFailed
	}
	return 0
}

type ifParser struct{ s string }

func (p *ifParser) take(prefix string) bool {
	rest, ok := strings.CutPrefix(p.s, prefix)
	if ok {
		p.s = strings.TrimLeft(rest, " \t")
	}
	return ok
}

func (p *ifParser) uri() *url.URL {
	if !strings.HasPrefix(p.s, "<") {
		return nil
	}
	raw, rest, ok := strings.Cut(p.s[1:], ">")
	if !ok || raw == "" || strings.ContainsAny(raw, " \t<") {
		return nil
	}
	// url.Parse leaves opaque tokens and raw queries unescaped. Validate
	// percent escapes there too, without changing the URI used for lookup.
	if _, err := url.PathUnescape(raw); err != nil {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	p.s = strings.TrimLeft(rest, " \t")
	return u
}

// A list is a nonempty conjunction. Parse all conditions even after a
// mismatch so malformed input cannot be hidden by a matching alternative.
func (p *ifParser) list(current string) (bool, bool) {
	match := true
	for {
		negated := p.take("Not")
		var equal bool
		if p.take("[") {
			// RFC 4918 sections 10.4.6 and 10.4.9 use spaces in quoted tags.
			tag, rest := scanETag(p.s, true)
			p.s = strings.TrimLeft(rest, " \t")
			if tag == "" || !p.take("]") {
				return false, false
			}
			equal = tag == current
		} else {
			// No lock tokens are active. A negated token therefore matches.
			if token := p.uri(); token == nil || !token.IsAbs() {
				return false, false
			}
		}
		match = match && (equal != negated)
		if p.take(")") {
			return match, true
		}
	}
}
