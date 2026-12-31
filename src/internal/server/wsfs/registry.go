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
	mu           sync.RWMutex
	idSource     sessionIdSource
	maxSessions  uint32
	lockWaitOpts lockWaitOptions
	sessions     map[string]*session // nil reserves the ID and quota during destruction
	userCounts   map[string]uint32
	ctx          context.Context

	stop context.CancelFunc
}

func NewSessionRegistry(c config.WSFS) *SessionRegistry {
	r := &SessionRegistry{
		idSource:     setupSessionIdSource(c),
		maxSessions:  c.MaxSessions,
		lockWaitOpts: newLockWaitOptions(c),
		sessions:     make(map[string]*session),
		userCounts:   make(map[string]uint32),
	}
	r.ctx, r.stop = context.WithCancel(context.Background())
	return r
}

func (r *SessionRegistry) Reconfigure(c config.WSFS) {
	r.mu.Lock()
	r.idSource = setupSessionIdSource(c)
	r.maxSessions = c.MaxSessions
	r.lockWaitOpts = newLockWaitOptions(c)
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
	var expired []*session

	r.mu.RLock()
	existsSession := len(r.sessions) > 0
	for _, s := range r.sessions {
		if s == nil {
			continue
		}

		if s.Lock.TryLock() {
			s.inactiveCount += 1
			if s.inactiveCount >= sessionInactiveMaxCount {
				// Transfer the lock to the cleanup goroutine.
				expired = append(expired, s)
				continue
			}
			s.Lock.Unlock()
		}
	}
	r.mu.RUnlock()

	for _, s := range expired {
		go r.destroySession(s)
	}
	return existsSession
}

func (r *SessionRegistry) getSession(id string) *session {
	r.mu.RLock()
	s := r.sessions[id]
	r.mu.RUnlock()
	return s
}

func (r *SessionRegistry) checkLimitsLocked(username string, userMaxSessions uint32) error {
	if r.maxSessions > 0 && uint64(len(r.sessions)) >= uint64(r.maxSessions) {
		return ErrGlobalSessionLimitReached
	}
	if userMaxSessions > 0 && r.userCounts[username] >= userMaxSessions {
		return ErrUserSessionLimitReached
	}
	return nil
}

func (r *SessionRegistry) newSession(username string, userMaxSessions uint32, storage *storage.Storage, fsIds util.FsIds, featureOpts FeatureOptions) (string, *session, error) {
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
		// Snapshot the current policy once, including for sessions resumed after reload.
		s.lockWaitOpts = r.lockWaitOpts
		r.sessions[id] = s
		r.userCounts[username]++
		r.mu.Unlock()

		log.Info().Str("Id", id).Msg("Session created")
		return id, s, nil
	}
}

// destroySession takes ownership of s.Lock after command dispatch has stopped.
// Never unlock it: a resume request may still hold a pointer obtained before
// the registry entry was replaced.
func (r *SessionRegistry) destroySession(s *session) {
	r.mu.Lock()
	if r.sessions[s.Id] != s {
		r.mu.Unlock()
		return
	}
	r.sessions[s.Id] = nil
	r.mu.Unlock()

	log.Info().Str("Id", s.Id).Msg("Destroying session")
	warned := make(chan struct{})
	timer := time.AfterFunc(120*time.Second, func() {
		log.Warn().Str("Id", s.Id).Msg("Session destruction has taken over 120 seconds")
		close(warned)
	})

	// Stop retries even if another process holds the conflicting lock.
	close(s.lockWaitDone)
	_ = s.cmdGroup.Wait()
	_ = s.reliableGroup.Wait()
	// Only reliable commands can start the retry worker.
	s.lockWaitGroup.Wait()
	s.clearFDs()

	if !timer.Stop() {
		// Keep the warning ahead of the completion log even at the deadline.
		<-warned
	}

	r.mu.Lock()
	delete(r.sessions, s.Id)
	if n := r.userCounts[s.Username] - 1; n > 0 {
		r.userCounts[s.Username] = n
	} else {
		delete(r.userCounts, s.Username)
	}
	r.mu.Unlock()
	log.Info().Str("Id", s.Id).Msg("Session destroyed")
}
