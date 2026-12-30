package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"wsfs-core/internal/server/config"
	internalerror "wsfs-core/internal/server/internalError"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/server/webdav"
	"wsfs-core/internal/server/webui"
	"wsfs-core/internal/server/wsfs"
	"wsfs-core/internal/util"
	"wsfs-core/version"

	"github.com/rs/zerolog/log"
)

var cacheIdRunes = []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")

const builtinRobotsTxt = "User-agent: *\nDisallow: /\n"

var _ = (internalerror.ErrorHandler)((*Server)(nil))

type Server struct {
	cacheId string

	webuiHandler  *webui.Handler
	webdavHandler *webdav.Handler
	wsfsHandler   *wsfs.Handler

	users     storage.Users
	anonymous *storage.User
	proxyAuth *config.ProxyAuth

	realIpHeader string
	serverHeader *string
	noIndex      bool
}

func NewServer(c config.Server, wsfsRegistry *wsfs.SessionRegistry) (s *Server, err error) {
	s = &Server{
		cacheId:      util.RandomString(8, cacheIdRunes),
		realIpHeader: c.RealIpHeader,
		serverHeader: c.ServerHeader,
		noIndex:      c.NoIndex,
	}

	if err = wsfs.ValidateLockWaitOptions(c.WSFS); err != nil {
		return
	}

	if c.ProxyAuth.Enable {
		if len(c.Users) > 0 || c.Anonymous.Enable || len(c.Storages) > 0 {
			err = errors.New("proxy auth can not be used together with users, anonymous, or storages")
			return
		}
		proxyAuth := c.ProxyAuth
		s.proxyAuth = &proxyAuth
	} else {
		s.users, s.anonymous, err = storage.NewUsers(c, anonymousUsername)
		if err != nil {
			return
		}
	}

	if c.Webdav.Webui.Enable && !c.Webdav.Enable {
		err = errors.New("webui enabled but webdav disabled")
		return
	}

	if c.Webdav.Enable {
		s.webdavHandler, err = webdav.NewHandler(c.Webdav, s)
		if err != nil {
			return
		}
	}

	if c.Webdav.Webui.Enable {
		s.webuiHandler, err = webui.NewHandler(c.Webdav.Webui, s.cacheId)
		if err != nil {
			return
		}
	}

	if c.WSFS.Enable {
		fsIds, resolveErr := c.FsIds.Resolve()
		if resolveErr != nil {
			err = resolveErr
			return
		}
		s.wsfsHandler = wsfs.NewHandler(s, fsIds, wsfs.FeatureOptions{
			EnableLink:         c.WSFS.EnableLink,
			AllowedXAttrPrefix: c.WSFS.AllowedXAttrPrefix,
		}, wsfsRegistry)
	}

	return
}

func (s *Server) ServeErrorPage(rsp http.ResponseWriter, req *http.Request, status int, msg string) {
	if s.webuiHandler != nil && (req.Method == "GET" || req.Method == "HEAD") {
		s.webuiHandler.ServeErrorPage(rsp, req, status, msg)
	} else {
		rsp.WriteHeader(status)
		rsp.Write([]byte(msg))
	}
}

func (s *Server) ServeError(rsp http.ResponseWriter, req *http.Request, err error) {
	if s.webuiHandler != nil && (req.Method == "GET" || req.Method == "HEAD") {
		s.webuiHandler.ServeError(rsp, req, err)
	} else {
		if errors.Is(err, internalerror.ErrInternalForbidden) {
			s.ServeErrorPage(rsp, req, http.StatusForbidden, "Forbidden")
		} else if errors.Is(err, internalerror.ErrInternalNotFound) {
			s.ServeErrorPage(rsp, req, http.StatusNotFound, "Not Found")
		} else {
			s.ServeErrorPage(rsp, req, http.StatusInternalServerError, err.Error())
		}
	}
}

func (s *Server) ServeErrorMessage(rsp http.ResponseWriter, req *http.Request, status int, msg string) {
	rsp.Header().Set("Content-Type", "text/plain")
	rsp.WriteHeader(status)
	rsp.Write([]byte(msg))
}

func (s *Server) serveRecover(rsp *responseWriter, req *http.Request, err any) {
	var brokenPipe bool
	if ne, ok := err.(*net.OpError); ok {
		var se *os.SyscallError
		if errors.As(ne, &se) {
			seStr := strings.ToLower(se.Error())
			if strings.Contains(seStr, "broken pipe") ||
				strings.Contains(seStr, "connection reset by peer") {
				brokenPipe = true
			}
		}
	}

	if brokenPipe {
		log.Warn().Str("From", req.RemoteAddr).Msg("Connection reset")
		return
	}

	log.Error().Str("From", req.RemoteAddr).Str("Err", fmt.Sprint(err)).Msg("Panic")

	if rsp.status == statusUnwritten {
		func() {
			defer func() {
				if err := recover(); err != nil {
					log.Warn().Str("From", req.RemoteAddr).Any("Err", err).Msg("Write response failed")
				}
			}()
			s.ServeError(rsp, req, internalerror.Wrap(err))
		}()
	}
}

func (s *Server) writeAuthRsp(rsp http.ResponseWriter) {
	rsp.Header().Set("WWW-Authenticate", `Basic charset="UTF-8"`)
	rsp.WriteHeader(http.StatusUnauthorized)
}

func (s *Server) writeMethodNotAllow(rsp http.ResponseWriter, allow string) {
	rsp.Header().Set("Allow", allow)
	rsp.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) serveRobotsTxt(rsp http.ResponseWriter, req *http.Request) {
	if s.webuiHandler != nil && s.webuiHandler.ServeRobotsTxt(rsp, req) {
		return
	}
	rsp.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rsp.Header().Set("Content-Length", strconv.Itoa(len(builtinRobotsTxt)))
	rsp.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		rsp.Write([]byte(builtinRobotsTxt))
	}
}

func isBasicAuthFailure(err error) bool {
	switch err {
	case ErrAuthHeaderNotExists, ErrAnonymous, ErrBadHttpAuthHeader, ErrUserNotExists, ErrHashMismatch:
		return true
	default:
		return false
	}
}

func (s *Server) authenticate(req *http.Request, mustLogin bool) (*storage.User, error) {
	if s.proxyAuth != nil {
		return proxyHeaderAuth(s.proxyAuth, req)
	}

	user, err := httpBasicAuth(s.users, req)
	if (err == ErrAuthHeaderNotExists || err == ErrAnonymous) && s.anonymous != nil && !mustLogin {
		return s.anonymous, nil
	}
	return user, err
}

func (s *Server) shouldServeRobotsTxt(req *http.Request, mustLogin bool, user *storage.User, authErr error) bool {
	if !s.noIndex || s.proxyAuth != nil || mustLogin {
		return false
	}
	if req.URL.Path != "/robots.txt" || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
		return false
	}
	return isBasicAuthFailure(authErr) || (user != nil && user == s.anonymous)
}

func (s *Server) writeAuthError(rsp http.ResponseWriter, req *http.Request, err error) {
	if s.proxyAuth != nil {
		log.Warn().Str("From", req.RemoteAddr).Err(err).Msg("Proxy auth failed")
		if errors.Is(err, ErrProxyAuthMissingHeader) {
			s.ServeErrorPage(rsp, req, http.StatusUnauthorized, "Unauthorized")
		} else {
			s.ServeErrorPage(rsp, req, http.StatusBadRequest, "Bad proxy auth header")
		}
		return
	}

	if isBasicAuthFailure(err) {
		s.writeAuthRsp(rsp)
		return
	}

	log.Error().Err(err).Msg("Unable to auth user")
	s.ServeError(rsp, req, internalerror.Wrap(err))
}

func rewriteRemoteAddr(req *http.Request, realIpHeader string) {
	if realIpHeader == "" {
		return
	}

	if addr := req.Header.Get(realIpHeader); addr != "" {
		addr, _, _ = strings.Cut(addr, ",")
		req.RemoteAddr = strings.TrimSpace(addr)
	}
}

func (s *Server) ServeHTTP(rsp_ http.ResponseWriter, req *http.Request) {
	rsp := newResponseWriter(rsp_)
	defer func() {
		if err := recover(); err != nil {
			s.serveRecover(rsp, req, err)
		} else {
			if rsp.status == -1 || rsp.status == http.StatusSwitchingProtocols {
				return
			}
			log.Info().Str("Path", req.RequestURI).Str("From", req.RemoteAddr).Int("Code", rsp.status).Msg("HTTP " + req.Method)
		}
	}()

	rewriteRemoteAddr(req, s.realIpHeader)
	if s.serverHeader != nil {
		if *s.serverHeader == "" {
			rsp.Header().Set("Server", "WSFS/"+version.Version)
		} else {
			rsp.Header().Set("Server", *s.serverHeader)
		}
	}
	if s.noIndex {
		rsp.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}

	if !util.IsAbsPathValid(req.URL.Path) {
		s.ServeErrorPage(rsp, req, http.StatusBadRequest, "invalid URL path")
		return
	}

	querys := req.URL.Query()
	if querys.Has("webui-assets") && s.webuiHandler != nil {
		if req.Method != "GET" && req.Method != "HEAD" {
			s.writeMethodNotAllow(rsp, "GET, HEAD")
		} else {
			s.webuiHandler.ServeAssets(rsp, req)
		}
		return
	}

	mustLogin := querys.Has("must-login")
	user, authErr := s.authenticate(req, mustLogin)
	if s.shouldServeRobotsTxt(req, mustLogin, user, authErr) {
		s.serveRobotsTxt(rsp, req)
		return
	}
	if authErr != nil {
		s.writeAuthError(rsp, req, authErr)
		return
	}

	if s.wsfsHandler != nil {
		if s.wsfsHandler.TryServerHTTP(rsp, req, user, querys.Has("wsfs")) {
			return
		}
	} else if querys.Has("wsfs") {
		s.writeMethodNotAllow(rsp, "")
		return
	}
	if s.webuiHandler != nil &&
		strings.HasSuffix(req.URL.Path, "/") &&
		(req.Method == "GET" || req.Method == "HEAD") {
		s.webuiHandler.ServeList(rsp, req, user)
	} else {
		if s.webdavHandler != nil {
			s.webdavHandler.ServeHTTP(rsp, req, user)
		} else {
			s.writeMethodNotAllow(rsp, "")
		}
	}
}
