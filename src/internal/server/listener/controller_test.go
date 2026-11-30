package listener

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"wsfs-core/internal/server/config"
)

func TestReloadSystemdTargetRules(t *testing.T) {
	t.Run("same target remains valid", func(t *testing.T) {
		source := newTestSource()
		controller := NewController(http.NotFoundHandler(), source)
		startTestController(t, controller, Target{Network: SystemdSocketNetwork, Address: "api"})

		applied := false
		committed, err := controller.Reload(
			Target{Network: SystemdSocketNetwork, Address: "api"},
			config.TLS{},
			func() { applied = true },
		)
		if err != nil {
			t.Fatalf("reload unchanged target: %v", err)
		}
		if !committed || !applied {
			t.Fatalf("reload result = committed %v, applied %v; want both true", committed, applied)
		}
		if got := source.listenerCount(); got != 1 {
			t.Fatalf("listener count = %d, want 1", got)
		}
	})

	t.Run("different systemd target is rejected", func(t *testing.T) {
		source := newTestSource()
		controller := NewController(http.NotFoundHandler(), source)
		startTestController(t, controller, Target{Network: SystemdSocketNetwork, Address: "api"})

		applied := false
		committed, err := controller.Reload(
			Target{Network: SystemdSocketNetwork, Address: "admin"},
			config.TLS{},
			func() { applied = true },
		)
		if err == nil {
			t.Fatal("reload unexpectedly accepted a different systemd target")
		}
		if committed || applied {
			t.Fatalf("failed reload result = committed %v, applied %v; want both false", committed, applied)
		}
	})

	t.Run("direct target cannot reload to systemd", func(t *testing.T) {
		controller := NewController(http.NotFoundHandler(), nil)
		controller.openSource = func(Target) (Source, error) { return newTestSource(), nil }
		startTestController(t, controller, Target{Network: "tcp", Address: "127.0.0.1:0"})

		applied := false
		committed, err := controller.Reload(
			Target{Network: SystemdSocketNetwork, Address: "api"},
			config.TLS{},
			func() { applied = true },
		)
		if err == nil {
			t.Fatal("reload unexpectedly accepted direct-to-systemd target")
		}
		if committed || applied {
			t.Fatalf("failed reload result = committed %v, applied %v; want both false", committed, applied)
		}
	})

	t.Run("systemd target can reload to direct", func(t *testing.T) {
		source := newTestSource()
		controller := NewController(http.NotFoundHandler(), source)
		controller.openSource = func(Target) (Source, error) { return newTestSource(), nil }
		startTestController(t, controller, Target{Network: SystemdSocketNetwork, Address: "api"})

		applied := false
		committed, err := controller.Reload(
			Target{Network: "tcp", Address: "127.0.0.1:0"},
			config.TLS{},
			func() { applied = true },
		)
		if err != nil {
			t.Fatalf("reload systemd-to-direct target: %v", err)
		}
		if !committed || !applied {
			t.Fatalf("reload result = committed %v, applied %v; want both true", committed, applied)
		}
		if !source.closedAfterListener() {
			t.Fatal("activated source was not closed after switching to a direct listener")
		}
	})
}

func TestDisabledTLSChangesDoNotReplaceGeneration(t *testing.T) {
	source := newTestSource()
	controller := NewController(http.NotFoundHandler(), source)
	target := Target{Network: SystemdSocketNetwork, Address: "api"}
	startTestController(t, controller, target)

	committed, err := controller.Reload(target, config.TLS{
		CertFile: "unused-new-certificate",
		KeyFile:  "unused-new-key",
	}, func() {})
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !committed {
		t.Fatal("reload was not committed")
	}
	if got := source.listenerCount(); got != 1 {
		t.Fatalf("listener count = %d, want 1", got)
	}
}

func TestTLSReloadClosesOldAcceptBeforeStartingReplacement(t *testing.T) {
	certFile, keyFile := writeTestCertificate(t)
	tlsSettings := config.TLS{
		Enable:   true,
		CertFile: certFile,
		KeyFile:  keyFile,
	}
	source := newTestSource()
	controller := NewController(http.NotFoundHandler(), source)
	target := Target{Network: SystemdSocketNetwork, Address: "api"}
	if err := controller.Start(target, tlsSettings); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = controller.Shutdown(context.Background()) })

	first := source.listener(t, 0)
	waitForSignal(t, first.accepting, "first listener Accept")

	applyCalled := false
	committed, err := controller.Reload(target, tlsSettings, func() {
		second := source.listener(t, 1)
		select {
		case <-first.closed:
			applyCalled = true
		default:
			t.Error("apply called before previous listener Close returned")
		}
		assertNoSignal(t, second.accepting, "replacement listener accepted before apply")
	})
	if err != nil {
		t.Fatalf("reload TLS listener: %v", err)
	}
	if !committed || !applyCalled {
		t.Fatalf("reload result = committed %v, applied %v; want both true", committed, applyCalled)
	}
	second := source.listener(t, 1)
	waitForSignal(t, second.accepting, "replacement listener Accept")
}

func TestShutdownClosesServingListenerBeforeSource(t *testing.T) {
	source := newTestSource()
	controller := NewController(http.NotFoundHandler(), source)
	startTestController(t, controller, Target{Network: SystemdSocketNetwork, Address: "api"})

	if err := controller.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if !source.closedAfterListener() {
		t.Fatal("source closed before its serving listener")
	}
}

func TestShutdownBeforeStartIsCleanStop(t *testing.T) {
	source := newTestSource()
	controller := NewController(http.NotFoundHandler(), source)

	if err := controller.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	err := controller.Start(Target{Network: SystemdSocketNetwork, Address: "api"}, config.TLS{})
	if !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("start after shutdown = %v, want %v", err, http.ErrServerClosed)
	}
	if exitErr := <-controller.Exit(); !errors.Is(exitErr, http.ErrServerClosed) {
		t.Fatalf("exit = %v, want %v", exitErr, http.ErrServerClosed)
	}
	if got := source.listenerCount(); got != 0 {
		t.Fatalf("listener count = %d, want 0", got)
	}
}

func TestFileSourceCreatesIndependentListeners(t *testing.T) {
	owner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("sandbox does not permit creating sockets: %v", err)
		}
		t.Fatalf("listen: %v", err)
	}
	tcpOwner := owner.(*net.TCPListener)
	file, err := tcpOwner.File()
	if err != nil {
		_ = owner.Close()
		t.Fatalf("duplicate listener file: %v", err)
	}
	if err := owner.Close(); err != nil {
		_ = file.Close()
		t.Fatalf("close original listener: %v", err)
	}

	source := NewFileSource(file)
	t.Cleanup(func() { _ = source.Close() })
	first, err := source.NewListener()
	if err != nil {
		t.Fatalf("create first listener: %v", err)
	}
	second, err := source.NewListener()
	if err != nil {
		_ = first.Close()
		t.Fatalf("create second listener while first is open: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Errorf("close first listener: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Errorf("close second listener: %v", err)
	}
}

func startTestController(t *testing.T, controller *Controller, target Target) {
	t.Helper()
	if err := controller.Start(target, config.TLS{}); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = controller.Shutdown(context.Background()) })
}

type testSource struct {
	lock      sync.Mutex
	listeners []*testListener
	closed    bool
	ordered   bool
}

func newTestSource() *testSource {
	return &testSource{ordered: true}
}

func (s *testSource) NewListener() (net.Listener, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.closed {
		return nil, errors.New("source is closed")
	}
	listener := &testListener{
		accepting: make(chan struct{}),
		closed:    make(chan struct{}),
	}
	s.listeners = append(s.listeners, listener)
	return listener, nil
}

func (s *testSource) Close() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	for _, listener := range s.listeners {
		select {
		case <-listener.closed:
		default:
			s.ordered = false
		}
	}
	s.closed = true
	return nil
}

func (s *testSource) listener(t *testing.T, index int) *testListener {
	t.Helper()
	s.lock.Lock()
	defer s.lock.Unlock()
	if len(s.listeners) <= index {
		t.Fatalf("listener %d was not created", index)
	}
	return s.listeners[index]
}

func (s *testSource) listenerCount() int {
	s.lock.Lock()
	defer s.lock.Unlock()
	return len(s.listeners)
}

func (s *testSource) closedAfterListener() bool {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.closed && s.ordered
}

type testListener struct {
	acceptOnce sync.Once
	closeOnce  sync.Once
	accepting  chan struct{}
	closed     chan struct{}
}

func (l *testListener) Accept() (net.Conn, error) {
	l.acceptOnce.Do(func() { close(l.accepting) })
	<-l.closed
	return nil, net.ErrClosed
}

func (l *testListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *testListener) Addr() net.Addr {
	return testAddr("test")
}

type testAddr string

func (a testAddr) Network() string { return string(a) }
func (a testAddr) String() string  { return string(a) }

func waitForSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", description)
	}
}

func assertNoSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
		t.Fatal(description)
	default:
	}
}

func writeTestCertificate(t *testing.T) (string, string) {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate private key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	directory := t.TempDir()
	certFile := filepath.Join(directory, "cert.pem")
	keyFile := filepath.Join(directory, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	privateKeyDER := x509.MarshalPKCS1PrivateKey(privateKey)
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: privateKeyDER}), 0o600); err != nil {
		t.Fatalf("write private key: %v", err)
	}
	return certFile, keyFile
}
