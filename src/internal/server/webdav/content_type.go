package webdav

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"wsfs-core/internal/server/config"

	"github.com/rs/zerolog/log"
)

const binaryContentType = "application/octet-stream"

func resolveContentTypeProbe(c config.Webdav) (config.ContentTypeProbe, error) {
	mode := config.ContentTypeProbeSafe
	if c.ContentTypeProbe != nil {
		mode = *c.ContentTypeProbe
		switch mode {
		case config.ContentTypeProbeDisable, config.ContentTypeProbeSafe, config.ContentTypeProbeAll:
		default:
			return "", fmt.Errorf("invalid Webdav.ContentTypeProbe %q: expected disable, safe or all", mode)
		}
	}
	if legacy := c.EnableContentTypeProbe; legacy != nil {
		mode = config.ContentTypeProbeDisable
		if *legacy {
			mode = config.ContentTypeProbeAll
		}
		log.Warn().Str("ContentTypeProbe", string(mode)).Msg("Webdav.EnableContentTypeProbe is deprecated and overrides Webdav.ContentTypeProbe")
	}
	return mode, nil
}

// PROPFIND passes nil to avoid opening every file in a directory.
func (h *Handler) fileContentType(name string, f *os.File) string {
	if h.contentTypeProbe == config.ContentTypeProbeDisable {
		return binaryContentType
	}
	ctype := mime.TypeByExtension(filepath.Ext(name))
	if ctype == "" {
		if f == nil {
			return binaryContentType
		}
		// Match ServeContent's fallback without changing the file offset.
		var buf [512]byte
		n, err := f.ReadAt(buf[:], 0)
		if err != nil && err != io.EOF {
			return binaryContentType
		}
		ctype = http.DetectContentType(buf[:n])
	}
	if h.contentTypeProbe != config.ContentTypeProbeAll && !isSafeContentType(ctype) {
		return binaryContentType
	}
	return ctype
}

func isSafeContentType(ctype string) bool {
	mediaType, _, err := mime.ParseMediaType(ctype)
	if err != nil {
		return false
	}
	switch mediaType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/avif",
		"image/bmp", "image/x-ms-bmp", "image/tiff", "image/x-icon", "image/vnd.microsoft.icon",
		"video/mp4", "video/webm", "video/quicktime", "video/mpeg", "video/ogg",
		"video/x-msvideo", "video/avi", "video/vnd.avi",
		"video/matroska", "video/x-matroska", "video/matroska-3d", "video/x-matroska-3d",
		"audio/matroska", "audio/x-matroska",
		"audio/mpeg", "audio/mp2", "audio/mp4", "audio/x-m4b", "audio/ogg", "audio/webm",
		"audio/wav", "audio/wave", "audio/x-wav", "audio/flac", "audio/aac",
		"audio/aiff", "audio/x-aiff", "audio/x-aifc", "audio/midi", "application/ogg",
		"text/plain", "text/x-log", "application/pdf",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation",
		"application/vnd.oasis.opendocument.text",
		"application/vnd.oasis.opendocument.spreadsheet",
		"application/vnd.oasis.opendocument.presentation":
		return true
	}
	return false
}
