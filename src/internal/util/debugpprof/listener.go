package debugpprof

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"
	"time"
)

const closeTimeout = 5 * time.Second

// Listener owns a local HTTP server exposing the standard Go pprof endpoints.
// Callers are responsible for exposing it only from explicitly enabled debug
// command paths.
type Listener struct {
	server *http.Server
	addr   string
}

// Start listens on address and serves Go pprof endpoints with a private mux.
func Start(address string) (*Listener, error) {
	if strings.TrimSpace(address) == "" {
		return nil, errors.New("listen address is empty")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}

	server := &http.Server{Handler: newMux()}
	service := &Listener{
		server: server,
		addr:   listener.Addr().String(),
	}
	go func() {
		_ = server.Serve(listener)
	}()
	return service, nil
}

// Address returns the concrete listener address, including an OS-assigned port.
func (l *Listener) Address() string {
	return l.addr
}

// Close stops accepting profiler requests and waits briefly for active ones.
func (l *Listener) Close() error {
	if l == nil || l.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	err := l.server.Shutdown(ctx)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}
