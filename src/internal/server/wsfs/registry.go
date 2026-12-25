package wsfs

import (
	"context"
	"errors"
	"sync"
	"time"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/util"

	"github.com/rs/zerolog/log"
)

const (
	sessionInactiveScanPeriod = 3 * time.Minute
	sessionInactiveMaxCount   = 5
)

var (
	ErrGlobalSessionLimitReached = errors.New("wsfs: global session limit reached")
	ErrUserSessionLimitReached   = errors.New("wsfs: user session limit reached")
)

type SessionRegistry struct {
	mu          sync.RWMutex
	idSource    sessionIdSource
	maxSessions int
	sessions    map[string]*session
	userCounts  map[string]int
	ctx         context.Context

	stop context.CancelFunc
}

func NewSessionRegistry(c config.WSFS) *SessionRegistry {
	r := &SessionRegistry{
		idSource:    setupSessionIdSource(c),
		maxSessions: c.MaxSessions,
		sessions:    make(map[string]*session),
		userCounts:  make(map[string]int),
	}
	r.ctx, r.stop = context.WithCancel(context.Background())
	return r
}

func (r *SessionRegistry) Reconfigure(c config.WSFS) {
	r.mu.Lock()
	r.idSource = setupSessionIdSource(c)
	r.maxSessions = c.MaxSessions
	r.mu.Unlock()
}

func (r *SessionRegistry) Stop() {
	r.stop()
}

func (r *SessionRegistry) CollectInactiveSessions() {
	for {
		time.Sleep(sessionInactiveScanPeriod)
		existsSession := r.collectInactiveOnce()
		if r.ctx.Err() != nil && !existsSession {
			return
		}
	}
}

func (r *SessionRegistry) collectInactiveOnce() bool {
	var expired []string

	r.mu.RLock()
	existsSession := len(r.sessions) > 0
	for id, s := range r.sessions {
		if s == nil {
			continue
		}

		if s.Lock.TryLock() {
			s.inactiveCount += 1
			if s.inactiveCount >= sessionInactiveMaxCount {
				// Keep s.Lock held until delSession removes it so no concurrent
				// resume can attach to an expiring session.
				expired = append(expired, id)
				continue
			}
			s.Lock.Unlock()
		}
	}
	r.mu.RUnlock()

	for _, id := range expired {
		r.delSession(id)
	}
	return existsSession
}

func (r *SessionRegistry) getSession(id string) *session {
	r.mu.RLock()
	s := r.sessions[id]
	r.mu.RUnlock()
	return s
}

func (r *SessionRegistry) checkLimitsLocked(username string, userMaxSessions int) error {
	if r.maxSessions > 0 && len(r.sessions) >= r.maxSessions {
		return ErrGlobalSessionLimitReached
	}
	if userMaxSessions > 0 && r.userCounts[username] >= userMaxSessions {
		return ErrUserSessionLimitReached
	}
	return nil
}

func (r *SessionRegistry) newSession(username string, userMaxSessions int, storage *storage.Storage, fsIds util.FsIds, featureOpts FeatureOptions) (string, *session, error) {
	var s *session
	for {
		r.mu.RLock()
		if err := r.checkLimitsLocked(username, userMaxSessions); err != nil {
			r.mu.RUnlock()
			return "", nil, err
		}
		idSource := r.idSource
		r.mu.RUnlock()

		id, err := idSource.New()
		if err != nil {
			return "", nil, err
		}

		// Construct the session outside r.mu so buffer allocation does not block
		// concurrent registry operations, and pre-lock s.Lock before publishing
		// so CollectInactiveSessions cannot race with the initial handshake.
		if s == nil {
			s = newSession(r, id, username, storage, fsIds, featureOpts)
			s.Lock.Lock()
		} else {
			s.Id = id
		}

		r.mu.Lock()
		if err := r.checkLimitsLocked(username, userMaxSessions); err != nil {
			r.mu.Unlock()
			s.Lock.Unlock()
			return "", nil, err
		}
		if _, exists := r.sessions[id]; exists {
			r.mu.Unlock()
			continue
		}
		r.sessions[id] = s
		r.userCounts[username]++
		r.mu.Unlock()

		log.Info().Str("Id", id).Msg("Session created")
		return id, s, nil
	}
}

func (r *SessionRegistry) delSession(id string) {
	r.mu.Lock()
	s, ok := r.sessions[id]
	if ok {
		delete(r.sessions, id)
		if s != nil {
			if n := r.userCounts[s.Username] - 1; n > 0 {
				r.userCounts[s.Username] = n
			} else {
				delete(r.userCounts, s.Username)
			}
		}
	}
	r.mu.Unlock()

	if !ok {
		return
	}
	if s != nil {
		s.clearFDs()
	}
	log.Info().Str("Id", id).Msg("Session destroyed")
}
