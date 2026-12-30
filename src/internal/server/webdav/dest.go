package webdav

import (
	"net/http"
	"net/url"
	"strings"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/util"
)

func getPathAndDest(st *storage.Storage, req *http.Request) (path string, dest string, err error) {
	path = st.Path + req.URL.Path

	desthdr := req.Header.Get("Destination")
	if desthdr == "" {
		err = errNoDestinationHeader
		return
	}

	var desturl *url.URL
	desturl, err = url.Parse(desthdr)
	if err != nil {
		err = errInvalidDestination
		return
	}

	if desturl.Host != "" && req.Host != "" && desturl.Host != req.Host {
		err = errDestinationHostDifferent
		return
	}

	if !util.IsAbsPathValid(desturl.Path) {
		err = errInvalidDestination
		return
	}

	// The storage root cannot be replaced by a COPY or MOVE.
	if desturl.Path == "/" {
		err = errDestinationIsRoot
		return
	}
	dest = st.Path + desturl.Path
	if strings.TrimSuffix(path, "/") == strings.TrimSuffix(dest, "/") {
		err = errDestinationEqualsSource
		return
	}
	return
}
