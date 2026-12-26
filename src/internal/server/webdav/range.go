package webdav

import (
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	errMalformedRange   = errors.New("malformed range")
	errUnsatisfiedRange = errors.New("range not satisfiable")
)

type writeOffset struct {
	offset int64
	whence int
}

var updateRangeExp = regexp.MustCompile(`^(?i:bytes=)(?:(\d+)-(\d*)|(-\d+))$`)

// parseUpdateRange parses a SabreDAV X-Update-Range header.
//
// REFERS:
//   - https://sabre.io/dav/http-patch/
func parseUpdateRange(s string) (writeOffset, error) {
	if strings.EqualFold(s, "append") {
		return writeOffset{offset: 0, whence: io.SeekEnd}, nil
	}

	m := updateRangeExp.FindStringSubmatch(s)
	if m == nil {
		return writeOffset{}, errMalformedRange
	}

	if m[1] != "" {
		start, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return writeOffset{}, errMalformedRange
		}
		if m[2] != "" {
			end, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				return writeOffset{}, errMalformedRange
			}
			if start > end {
				return writeOffset{}, errUnsatisfiedRange
			}
		}
		return writeOffset{offset: start, whence: io.SeekStart}, nil
	}

	offset, err := strconv.ParseInt(m[3], 10, 64)
	if err != nil {
		return writeOffset{}, errMalformedRange
	}
	return writeOffset{offset: offset, whence: io.SeekEnd}, nil
}

func parseNonNegInt64(s string) (int64, error) {
	if s == "" {
		return 0, errMalformedRange
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errMalformedRange
		}
	}
	return strconv.ParseInt(s, 10, 64)
}

// parseContentRange parses a Content-Range header for Apache-style Partial PUT.
//
// Follows RFC 9110 §14.4 and Apache mod_dav's dav_parse_range:
//   Content-Range: bytes <first-pos>-<last-pos>/(<complete-length>|*)
func parseContentRange(s string) (writeOffset, error) {
	if len(s) < 6 || !strings.EqualFold(s[:6], "bytes ") {
		return writeOffset{}, errMalformedRange
	}

	rangePart, totalPart, ok := strings.Cut(s[6:], "/")
	if !ok || strings.Contains(totalPart, "/") {
		return writeOffset{}, errMalformedRange
	}

	startStr, endStr, ok := strings.Cut(rangePart, "-")
	if !ok {
		return writeOffset{}, errMalformedRange
	}

	start, err := parseNonNegInt64(startStr)
	if err != nil {
		return writeOffset{}, errMalformedRange
	}
	end, err := parseNonNegInt64(endStr)
	if err != nil || end < start {
		return writeOffset{}, errMalformedRange
	}

	if totalPart != "*" {
		total, err := parseNonNegInt64(totalPart)
		if err != nil || total <= end {
			return writeOffset{}, errMalformedRange
		}
	}

	return writeOffset{offset: start, whence: io.SeekStart}, nil
}
