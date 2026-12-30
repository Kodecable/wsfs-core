package webui

import (
	"embed"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"wsfs-core/internal/server/config"
	internalerror "wsfs-core/internal/server/internalError"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/webui/templates"

	"github.com/rs/zerolog/log"
)

//go:embed resources/*
var builtinResources embed.FS

type Handler struct {
	customResources string
	cacheId         string
	showDirSize     bool
	hideDirSlash    bool
	customCSS       bool
	customJS        bool
}

func NewHandler(c config.Webui, cacheId string) (h *Handler, err error) {
	h = &Handler{
		cacheId:         cacheId,
		showDirSize:     c.ShowDirSize,
		hideDirSlash:    c.HideDirSlash,
		customResources: c.CustomResources,
	}

	if h.customResources != "" {
		if _, err := os.Stat(filepath.Join(h.customResources, "custom.css")); err == nil {
			h.customCSS = true
		}
		if _, err := os.Stat(filepath.Join(h.customResources, "custom.js")); err == nil {
			h.customJS = true
		}
	}

	return
}

func (w *Handler) ServeList(rsp http.ResponseWriter, req *http.Request, user *storage.User) {
	rsp.Header().Set("Content-Type", "text/html")
	rsp.Header().Set("Accept-Ranges", "none")

	apath := user.Storage.Path + req.URL.Path
	f, err := os.Open(apath)
	if err != nil {
		log.Warn().Err(err).Str("Path", apath).Msg("Open dir failed")
		w.serveListError(rsp, req, err)
		return
	}
	defer f.Close()

	w.streamList(rsp, req, user, apath, f, listReadDirBatchSize)
}

func (w *Handler) serveListError(rsp http.ResponseWriter, req *http.Request, err error) {
	if os.IsNotExist(err) {
		err = internalerror.ErrInternalNotFound
	} else if os.IsPermission(err) {
		err = internalerror.ErrInternalForbidden
	} else {
		err = internalerror.Wrap(err)
	}
	w.ServeError(rsp, req, err)
}

func (w *Handler) ServeAssets(rsp http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.URL.Path, "/js/") ||
		strings.HasPrefix(req.URL.Path, "/css/") ||
		strings.HasPrefix(req.URL.Path, "/img/") {
		http.ServeFileFS(rsp, req, builtinResources, "resources"+req.URL.Path)
		return
	}

	if strings.HasPrefix(req.URL.Path, "/custom/") {
		http.ServeFile(rsp, req, path.Join(w.customResources, req.URL.Path[7:]))
		return
	}

	w.ServeError(rsp, req, internalerror.ErrInternalNotFound)
}

func (w *Handler) ServeRobotsTxt(rsp http.ResponseWriter, req *http.Request) bool {
	if w.customResources == "" {
		return false
	}
	name := filepath.Join(w.customResources, "robots.txt")
	// Skip special files such as FIFOs before opening, then check the opened file.
	if fi, err := os.Stat(name); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	http.ServeContent(rsp, req, fi.Name(), fi.ModTime(), f)
	return true
}

func (w *Handler) ServeErrorPage(rsp http.ResponseWriter, _ *http.Request, status int, msg string) {
	rsp.WriteHeader(status)
	templates.WriteError(rsp, w.cacheId, status, msg, w.customCSS, w.customJS)
}

func (w *Handler) ServeError(rsp http.ResponseWriter, req *http.Request, err error) {
	if errors.Is(err, internalerror.ErrInternalNotFound) {
		w.ServeErrorPage(rsp, req, http.StatusNotFound, "Not found")
	} else if errors.Is(err, internalerror.ErrInternalForbidden) {
		w.ServeErrorPage(rsp, req, http.StatusForbidden, "Forbidden")
	} else {
		w.ServeErrorPage(rsp, req, http.StatusInternalServerError, err.Error())
	}
}
