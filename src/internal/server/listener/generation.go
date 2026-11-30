package listener

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"wsfs-core/internal/server/config"
)

type managedListener struct {
	net.Listener

	closeOnce sync.Once
	closeErr  error
	closed    chan struct{}
	readyOnce sync.Once
	ready     chan struct{}
}

func newManagedListener(listener net.Listener) *managedListener {
	return &managedListener{
		Listener: listener,
		closed:   make(chan struct{}),
		ready:    make(chan struct{}),
	}
}

func (l *managedListener) Accept() (net.Conn, error) {
	l.readyOnce.Do(func() { close(l.ready) })
	return l.Listener.Accept()
}

func (l *managedListener) Close() error {
	l.closeOnce.Do(func() {
		l.closeErr = l.Listener.Close()
		close(l.closed)
	})
	return l.closeErr
}

func (l *managedListener) waitClosed() error {
	<-l.closed
	return l.closeErr
}

// generation is one HTTP serving generation over a Source.
type generation struct {
	httpServer *http.Server
	listener   *managedListener
	tlsEnabled bool

	done      chan struct{}
	serveErr  error
	stopping  atomic.Bool
	startOnce sync.Once
}

func newGeneration(source Source, tlsSettings config.TLS, handler http.Handler) (*generation, error) {
	var tlsConfig *tls.Config
	if tlsSettings.Enable {
		cert, err := tls.LoadX509KeyPair(tlsSettings.CertFile, tlsSettings.KeyFile)
		if err != nil {
			return nil, err
		}
		tlsConfig = &tls.Config{
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				return &cert, nil
			},
		}
	}

	rawListener, err := source.NewListener()
	if err != nil {
		return nil, err
	}

	listener := newManagedListener(rawListener)
	return &generation{
		httpServer: &http.Server{
			Handler:   handler,
			TLSConfig: tlsConfig,
		},
		listener:   listener,
		tlsEnabled: tlsSettings.Enable,
		done:       make(chan struct{}),
	}, nil
}

func (g *generation) start() error {
	started := false
	g.startOnce.Do(func() {
		started = true
		go func() {
			defer g.listener.Close()
			if g.tlsEnabled {
				g.serveErr = g.httpServer.ServeTLS(g.listener, "", "")
			} else {
				g.serveErr = g.httpServer.Serve(g.listener)
			}
			close(g.done)
		}()
	})
	if !started {
		return errors.New("listener generation already started")
	}

	select {
	case <-g.listener.ready:
		return nil
	case <-g.done:
		return g.serveErr
	}
}

// closeUnstarted releases the listener of a generation that never served.
// managedListener.Close is idempotent, so this is safe even after Serve closed
// the listener itself.
func (g *generation) closeUnstarted() error {
	return g.listener.Close()
}
