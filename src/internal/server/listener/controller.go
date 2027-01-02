package listener

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"wsfs-core/internal/server/config"
)

// Controller owns the listening socket and the active HTTP serving generation.
type Controller struct {
	handler       http.Handler
	initialSource Source
	openSource    func(Target) (Source, error)

	operationLock sync.Mutex
	target        Target
	tls           config.TLS
	source        Source
	current       atomic.Pointer[generation]
	closed        atomic.Bool

	exit     chan error
	exitOnce sync.Once
}

func NewController(handler http.Handler, initialSource Source) *Controller {
	return &Controller{
		handler:       handler,
		initialSource: initialSource,
		openSource:    newNetworkSource,
		exit:          make(chan error, 1),
	}
}

func (c *Controller) Exit() <-chan error {
	return c.exit
}

func (c *Controller) Start(target Target, tlsSettings config.TLS) error {
	c.operationLock.Lock()
	defer c.operationLock.Unlock()

	if c.closed.Load() {
		// Shutdown won the race against startup; treat it as a clean stop.
		return http.ErrServerClosed
	}
	if c.current.Load() != nil {
		return errors.New("listener controller has already been started")
	}

	source, err := c.sourceForStart(target)
	if err != nil {
		return err
	}

	generation, err := newGeneration(source, tlsSettings, c.handler)
	if err != nil {
		_ = source.Close()
		return err
	}

	c.target = target
	c.tls = tlsSettings
	c.source = source
	c.current.Store(generation)

	if err := generation.start(); err != nil {
		c.source = nil
		c.current.Store(nil)
		_ = source.Close()
		return err
	}
	c.observe(generation)
	return nil
}

func (c *Controller) sourceForStart(target Target) (Source, error) {
	if target.IsSystemdSocket() {
		source := c.initialSource
		if source == nil {
			return nil, errors.New("systemd socket listener was not provided at process startup")
		}
		c.initialSource = nil
		return source, nil
	}
	if c.initialSource != nil {
		return nil, errors.New("an inherited listener was provided for a non-systemd target")
	}
	return c.openSource(target)
}

// Reload prepares a replacement before stopping the active Accept loop. apply
// runs after that loop has stopped and before the replacement starts accepting.
func (c *Controller) Reload(target Target, tlsSettings config.TLS, apply func()) (committed bool, err error) {
	c.operationLock.Lock()
	defer c.operationLock.Unlock()

	previousGeneration := c.current.Load()
	if c.closed.Load() || previousGeneration == nil {
		return false, errors.New("listener controller is not running")
	}
	previousTarget := c.target
	previousTLS := c.tls
	previousSource := c.source

	if target == previousTarget && !previousTLS.Enable && !tlsSettings.Enable {
		apply()
		c.tls = tlsSettings
		return true, nil
	}
	if target != previousTarget && target.IsSystemdSocket() {
		return false, fmt.Errorf(
			"cannot reload listener to systemd socket target %q; active target is %s %q",
			target.Address,
			previousTarget.Network,
			previousTarget.Address,
		)
	}
	if target != previousTarget && sameFilesystemUnixPath(previousTarget, target) {
		return false, fmt.Errorf(
			"cannot reload listener to unix socket %q; path resolves to active listener %q",
			target.Address,
			previousTarget.Address,
		)
	}

	nextSource := previousSource
	ownsNextSource := false
	if target != previousTarget {
		nextSource, err = c.openSource(target)
		if err != nil {
			return false, err
		}
		ownsNextSource = true
	}

	nextGeneration, err := newGeneration(nextSource, tlsSettings, c.handler)
	if err != nil {
		if ownsNextSource {
			_ = nextSource.Close()
		}
		return false, err
	}
	defer func() {
		if committed {
			return
		}
		_ = nextGeneration.closeUnstarted()
		if ownsNextSource {
			_ = nextSource.Close()
		}
	}()

	previousGeneration.stopping.Store(true)
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- previousGeneration.httpServer.Shutdown(context.Background())
	}()
	if err := previousGeneration.listener.waitClosed(); err != nil {
		c.finish(fmt.Errorf("close previous listener: %w", err))
		return false, err
	}

	apply()
	c.target = target
	c.tls = tlsSettings
	c.source = nextSource
	c.current.Store(nextGeneration)
	committed = true

	startErr := nextGeneration.start()
	if startErr != nil {
		c.finish(fmt.Errorf("start replacement listener: %w", startErr))
	} else {
		c.observe(nextGeneration)
	}

	var sourceErr error
	if ownsNextSource {
		sourceErr = previousSource.Close()
	}
	// Keep operationLock while draining so a concurrent Shutdown also waits for
	// the previous generation's in-flight requests.
	shutdownErr := <-shutdownDone
	return true, errors.Join(
		wrapError("start replacement listener", startErr),
		wrapError("close previous listener source", sourceErr),
		wrapHTTPShutdownError(shutdownErr),
	)
}

func (c *Controller) Shutdown(ctx context.Context) error {
	c.operationLock.Lock()
	defer c.operationLock.Unlock()

	if c.closed.Swap(true) {
		return nil
	}
	source := c.source
	generation := c.current.Load()

	if generation == nil {
		if c.initialSource != nil {
			_ = c.initialSource.Close()
			c.initialSource = nil
		}
		c.finish(http.ErrServerClosed)
		return nil
	}

	generation.stopping.Store(true)
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- generation.httpServer.Shutdown(ctx)
	}()

	listenerErr := generation.listener.waitClosed()
	sourceErr := source.Close()
	shutdownErr := <-shutdownDone
	c.finish(http.ErrServerClosed)
	return errors.Join(listenerErr, sourceErr, shutdownErr)
}

func (c *Controller) observe(generation *generation) {
	go func() {
		<-generation.done
		if generation.stopping.Load() {
			return
		}

		isCurrent := !c.closed.Load() && c.current.Load() == generation
		if isCurrent {
			c.finish(generation.serveErr)
		}
	}()
}

func (c *Controller) finish(err error) {
	c.exitOnce.Do(func() { c.exit <- err })
}

func wrapError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func wrapHTTPShutdownError(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("shutdown previous HTTP server: %w", err)
}
