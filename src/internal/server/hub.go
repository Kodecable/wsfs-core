package server

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/listener"
	"wsfs-core/internal/server/wsfs"

	"github.com/rs/zerolog/log"
)

type instance struct {
	server *Server
}

type HubOption func(*Hub)

// WithInitialListenerSource provides the Source selected from process-startup
// socket activation. The Hub takes ownership of source.
func WithInitialListenerSource(source listener.Source) HubOption {
	return func(h *Hub) {
		h.initialListenerSource = source
	}
}

type Hub struct {
	GetConfig func() (config.Server, error)

	inst atomic.Pointer[instance]

	initialListenerSource listener.Source
	listenerController    atomic.Pointer[listener.Controller]

	lock            sync.Mutex
	reloadReentrant atomic.Bool
	wsfsRegistry    atomic.Pointer[wsfs.SessionRegistry]
}

func NewHub(options ...HubOption) (h *Hub, err error) {
	h = new(Hub)
	for _, option := range options {
		option(h)
	}
	return
}

func (h *Hub) ServeHTTP(rsp http.ResponseWriter, req *http.Request) {
	inst := h.inst.Load()
	if inst == nil || inst.server == nil {
		http.Error(rsp, "server unavailable", http.StatusServiceUnavailable)
		return
	}
	inst.server.ServeHTTP(rsp, req)
}

func (h *Hub) Run(c config.Server) error {
	listenerController := listener.NewController(h, h.initialListenerSource)
	h.listenerController.Store(listenerController)
	h.initialListenerSource = nil
	defer func() {
		if err := listenerController.Shutdown(context.Background()); err != nil {
			log.Error().Err(err).Msg("Listener shutdown failed")
		}
		if registry := h.wsfsRegistry.Load(); registry != nil {
			registry.Stop()
		}
	}()

	listenerTarget := listener.Target{
		Network: c.Listener.Network,
		Address: c.Listener.Address,
	}
	pendingReload, err := h.startServing(c, listenerController, listenerTarget)
	if err != nil {
		return err
	}

	log.Warn().Str("Net", listenerTarget.Network).Str("Addr", listenerTarget.Address).Msg("Listening")
	if pendingReload {
		h.IssueReload()
	}
	return <-listenerController.Exit()
}

// startServing installs the session registry and starts the first serving
// generation. It holds the reload lock from before the registry is prepared
// until the listener serves, so no reload can observe a missing registry and
// install a second one that the new server would not be using.
func (h *Hub) startServing(
	c config.Server,
	listenerController *listener.Controller,
	target listener.Target,
) (pendingReload bool, err error) {
	h.lock.Lock()
	defer h.lock.Unlock()

	registry, commitRegistry, abortRegistry := h.prepareWSFSRegistry(c.WSFS)
	defer abortRegistry()

	server, err := NewServer(c, registry)
	if err != nil {
		return false, err
	}
	commitRegistry()
	h.inst.Store(&instance{server: server})

	if err := listenerController.Start(target, c.Listener.TLS); err != nil {
		return false, err
	}

	// Reloads requested while startup held the lock were folded; honour them now
	// that the listener is serving.
	return h.reloadReentrant.CompareAndSwap(true, false), nil
}

func (h *Hub) IssueReload() {
	if !h.lock.TryLock() {
		log.Warn().Msg("Reload has been postponed: Server is in reloading")
		h.reloadReentrant.Store(true)
		return
	}
	log.Warn().Msg("Reloading")

	go h.doReload()
}

func (h *Hub) doReload() {
	defer func() {
		err := recover()
		if err != nil {
			log.Error().Any("Error", err).Msg("Panic during reloading")
		}

		h.lock.Unlock()
		if h.reloadReentrant.CompareAndSwap(true, false) {
			h.IssueReload()
		}
	}()

	conf, err := h.GetConfig()
	if err != nil {
		log.Error().Err(err).Msg("Reload failed: Unable to decode new config")
		return
	}

	listenerController := h.listenerController.Load()
	if listenerController == nil {
		log.Error().Msg("Reload failed: Listener is not running")
		return
	}
	registry, commitRegistry, abortRegistry := h.prepareWSFSRegistry(conf.WSFS)
	defer abortRegistry()
	server, err := NewServer(conf, registry)
	if err != nil {
		log.Error().Err(err).Msg("Reload failed: Unable to create server")
		return
	}

	listenerTarget := listener.Target{
		Network: conf.Listener.Network,
		Address: conf.Listener.Address,
	}
	committed, err := listenerController.Reload(listenerTarget, conf.Listener.TLS, func() {
		commitRegistry()
		h.inst.Store(&instance{server: server})
	})
	if err != nil {
		if committed {
			log.Error().Err(err).Msg("Reload committed with listener cleanup failure")
		} else {
			log.Error().Err(err).Msg("Reload failed: Unable to switch listener")
		}
		return
	}

	log.Warn().Str("Net", listenerTarget.Network).Str("Addr", listenerTarget.Address).Msg("Reloaded")
}

func (h *Hub) IssueShutdown() {
	log.Warn().Msg("Shutting down")
	if listenerController := h.listenerController.Load(); listenerController != nil {
		// Intentionally wait without a deadline so active HTTP requests can
		// finish. Hijacked WSFS connections are managed by the session registry.
		if err := listenerController.Shutdown(context.Background()); err != nil {
			log.Error().Err(err).Msg("Server shutdown failed")
		}
	}
	if registry := h.wsfsRegistry.Load(); registry != nil {
		registry.Stop()
	}
}

// prepareWSFSRegistry returns the session registry for c together with the
// commit and abort steps. Callers must hold h.lock from before this call until
// commit has run: startup installs the registry before a reload can run, so the
// registry is installed at most once and the install needs no CAS.
//
// Without that lock the reload can lose the install to startup and still commit
// its server: a reload prepares a fresh registry (no registry installed yet),
// startup installs its own and starts serving, then the reload's commit finds
// another registry in place and the deferred abort stops the fresh one, which
// the committed server was built around.
func (h *Hub) prepareWSFSRegistry(c config.WSFS) (
	registry *wsfs.SessionRegistry,
	commit func(),
	abort func(),
) {
	if !c.Enable {
		return nil, func() {}, func() {}
	}

	if registry = h.wsfsRegistry.Load(); registry != nil {
		return registry, func() {
			registry.Reconfigure(c)
		}, func() {}
	}

	registry = wsfs.NewSessionRegistry(c)
	// commit and abort run in the goroutine that holds h.lock, so a plain bool
	// is enough to keep a committed registry from being stopped by abort.
	committed := false
	commit = func() {
		committed = true
		h.wsfsRegistry.Store(registry)
		go registry.CollectInactiveSessions()
	}
	abort = func() {
		if !committed {
			registry.Stop()
		}
	}
	return
}
