package webui

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/webui/templates"

	"github.com/rs/zerolog/log"
)

const listReadDirBatchSize = 64

type dirReader interface {
	ReadDir(n int) ([]os.DirEntry, error)
}

// apath ends with '/'
func (w *Handler) streamList(rsp http.ResponseWriter, req *http.Request, user *storage.User, apath string, dir dirReader, batchSize int) {
	if req.Method == http.MethodHead {
		if _, err := dir.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
			log.Warn().Err(err).Str("Path", apath).Msg("Read dir failed")
			w.serveListError(rsp, req, err)
			return
		}
		rsp.WriteHeader(http.StatusOK)
		return
	}

	entries, readErr := dir.ReadDir(batchSize)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		log.Warn().Err(readErr).Str("Path", apath).Msg("Read dir failed")
		w.serveListError(rsp, req, readErr)
		return
	}

	paths := strings.Split(req.URL.Path[:len(req.URL.Path)-1], "/")
	rsp.WriteHeader(http.StatusOK)
	templates.WriteListBegin(rsp, w.cacheId, paths, w.customCSS, w.customJS, user.ReadOnly)

	empty := true
	batch := make([]templates.FileInfo, 0, batchSize)
	ctx := req.Context()

	for {
		if len(entries) > 0 {
			empty = false
			batch = dirEntriesToFileInfos(apath, entries, batch[:0])
			templates.WriteListItems(rsp, batch, w.showDirSize, w.hideDirSlash)
		}

		if errors.Is(readErr, io.EOF) {
			break
		}
		if ctx.Err() != nil {
			return
		}

		entries, readErr = dir.ReadDir(batchSize)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			log.Warn().Err(readErr).Str("Path", apath).Msg("Read dir failed")
			if len(entries) > 0 {
				empty = false
				batch = dirEntriesToFileInfos(apath, entries, batch[:0])
				templates.WriteListItems(rsp, batch, w.showDirSize, w.hideDirSlash)
			}
			break
		}
	}

	templates.WriteListEnd(rsp, empty)
}

func dirEntriesToFileInfos(apath string, entries []os.DirEntry, dst []templates.FileInfo) []templates.FileInfo {
	for _, entry := range entries {
		dst = append(dst, dirEntryToFileInfo(apath, entry))
	}
	return dst
}

func dirEntryToFileInfo(apath string, entry os.DirEntry) templates.FileInfo {
	name := entry.Name()
	var fi os.FileInfo
	var err error

	if entry.Type() == os.ModeSymlink {
		fi, err = os.Stat(apath + name)
		if err != nil {
			log.Warn().Err(err).Str("Path", apath+name).Msg("Stat symlink failed")
			fi, err = entry.Info()
		}
	} else {
		fi, err = entry.Info()
	}

	if err != nil {
		//log.Warn().Err(err).Str("Path", apath+name).Msg("Stat entry failed")
		//This may be very common on Linux servers.
		return templates.FileInfo{
			Name:  name,
			IsDir: entry.IsDir(),
			Size:  0,
			MTime: time.Unix(0, 0).UTC(),
		}
	}

	return templates.FileInfo{
		Name:  name,
		IsDir: fi.IsDir(),
		MTime: fi.ModTime(),
		Size:  fi.Size(),
	}
}
