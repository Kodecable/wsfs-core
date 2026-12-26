package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"

	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/bcrypt"
)

const (
	anonymousUsername = "anonymous"

	headerProxyAuthUserName        = "X-Wsfs-User-Name"
	headerProxyAuthUserPath        = "X-Wsfs-User-Path"
	headerProxyAuthUserReadOnly    = "X-Wsfs-User-ReadOnly"
	headerProxyAuthUserMaxSessions = "X-Wsfs-User-MaxSessions"
)

var (
	ErrBadHttpAuthHeader        = errors.New("bad http auth header")
	ErrUserNotExists            = errors.New("user not exists")
	ErrHashMismatch             = errors.New("password hash mismatch")
	ErrAuthHeaderNotExists      = errors.New("http auth header not exists")
	ErrAnonymous                = errors.New("anonymous user")
	ErrProxyAuthMissingHeader   = errors.New("proxy auth header missing")
	ErrProxyAuthInvalidHeader   = errors.New("proxy auth header invalid")
	ErrProxyAuthDuplicateHeader = errors.New("proxy auth header duplicated")
)

func checkPassword(user *storage.User, password []byte) (err error) {
	err = bcrypt.CompareHashAndPassword(user.Password, password)

	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return ErrHashMismatch
	}
	return err
}

func authUser(users map[string]*storage.User, username, password string) (*storage.User, error) {
	var user *storage.User
	var ok bool

	if user, ok = users[username]; !ok {
		if username == anonymousUsername {
			return nil, ErrAnonymous
		}
		log.Info().Str("Name", username).Msg("User not exists")
		return nil, ErrUserNotExists
	}

	return user, checkPassword(user, []byte(password))
}

func httpBasicAuth(users map[string]*storage.User, req *http.Request) (*storage.User, error) {
	if req.Header.Get("Authorization") == "" {
		return nil, ErrAuthHeaderNotExists
	}

	username, password, ok := req.BasicAuth()
	if !ok {
		return nil, ErrBadHttpAuthHeader
	}

	return authUser(users, username, password)
}

func getRequiredSingleHeader(header http.Header, key string) (string, error) {
	values := header.Values(key)
	switch len(values) {
	case 0:
		return "", fmt.Errorf("%w: %s", ErrProxyAuthMissingHeader, key)
	case 1:
		return values[0], nil
	default:
		return "", fmt.Errorf("%w: %s", ErrProxyAuthDuplicateHeader, key)
	}
}

// parseProxyHeader reads the required single-valued header key and converts
// it with parse, wrapping parse failures as ErrProxyAuthInvalidHeader.
func parseProxyHeader[T any](header http.Header, key string, parse func(string) (T, error)) (T, error) {
	raw, err := getRequiredSingleHeader(header, key)
	if err != nil {
		var zero T
		return zero, err
	}
	v, err := parse(raw)
	if err != nil {
		return v, fmt.Errorf("%w: %s: %v", ErrProxyAuthInvalidHeader, key, err)
	}
	return v, nil
}

func parseProxyUsername(v string) (string, error) {
	return v, storage.ValidateUsername(v)
}

func parseProxyMaxSessions(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, err
	}
	return n, storage.ValidateMaxSessions(n)
}

func proxyHeaderAuth(cfg *config.ProxyAuth, req *http.Request) (*storage.User, error) {
	name, err := parseProxyHeader(req.Header, headerProxyAuthUserName, parseProxyUsername)
	if err != nil {
		return nil, err
	}
	st, err := parseProxyHeader(req.Header, headerProxyAuthUserPath, func(v string) (*storage.Storage, error) {
		if cfg.PercentEncodedPath {
			var err error
			if v, err = url.PathUnescape(v); err != nil {
				return nil, err
			}
		}
		return storage.NewStorageFromAbsPath(v)
	})
	if err != nil {
		return nil, err
	}
	readOnly, err := parseProxyHeader(req.Header, headerProxyAuthUserReadOnly, strconv.ParseBool)
	if err != nil {
		return nil, err
	}
	maxSessions, err := parseProxyHeader(req.Header, headerProxyAuthUserMaxSessions, parseProxyMaxSessions)
	if err != nil {
		return nil, err
	}

	return &storage.User{
		Name:        name,
		ReadOnly:    readOnly,
		Storage:     st,
		MaxSessions: maxSessions,
	}, nil
}
