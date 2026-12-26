package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/listener"
	"wsfs-core/internal/server/storage"
	"wsfs-core/internal/share/wsfsprotocol"

	"github.com/coder/websocket"
	"golang.org/x/crypto/bcrypt"
)

func TestHubReloadKeepsStateWhenServerPreparationFails(t *testing.T) {
	hub, err := NewHub()
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	currentServer := new(Server)
	hub.inst.Store(&instance{server: currentServer})
	hub.listenerController.Store(listener.NewController(hub, nil))
	hub.GetConfig = func() (config.Server, error) {
		return config.Server{
			Webdav: config.Webdav{Webui: config.Webui{Enable: true}},
			WSFS:   config.WSFS{Enable: true},
		}, nil
	}

	runHubReload(t, hub)

	if got := hub.inst.Load().server; got != currentServer {
		t.Fatal("failed reload replaced the active server")
	}
	if registry := hub.wsfsRegistry.Load(); registry != nil {
		registry.Stop()
		t.Fatal("failed reload committed a session registry")
	}
}

func TestHubReloadCommitsServerAndRegistryTogether(t *testing.T) {
	hub, err := NewHub()
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	controller := newStartedTestController(t, hub)
	currentServer := new(Server)
	hub.inst.Store(&instance{server: currentServer})
	hub.listenerController.Store(controller)
	hub.GetConfig = func() (config.Server, error) {
		return config.Server{
			Listener: config.Listener{
				Network: listener.SystemdSocketNetwork,
				Address: "test",
			},
			WSFS: config.WSFS{Enable: true},
		}, nil
	}

	runHubReload(t, hub)

	if got := hub.inst.Load().server; got == currentServer {
		t.Fatal("successful reload did not replace the active server")
	}
	registry := hub.wsfsRegistry.Load()
	if registry == nil {
		t.Fatal("successful reload did not commit the session registry")
	}
	registry.Stop()
}

func runHubReload(t *testing.T, hub *Hub) {
	t.Helper()
	hub.lock.Lock()
	hub.doReload()
}

func TestHubStartupInstallsRegistryBeforeServing(t *testing.T) {
	hub, err := NewHub()
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	controller := newUnstartedTestController(t, hub)

	pendingReload, err := hub.startServing(
		config.Server{WSFS: config.WSFS{Enable: true}},
		controller,
		testTarget(),
	)
	if err != nil {
		t.Fatalf("start serving: %v", err)
	}
	if pendingReload {
		t.Fatal("startup reported a reload that was never requested")
	}

	registry := hub.wsfsRegistry.Load()
	if registry == nil {
		t.Fatal("startup did not install the session registry")
	}
	t.Cleanup(registry.Stop)
	if hub.inst.Load() == nil {
		t.Fatal("startup did not install the server")
	}
}

func TestHubStartupHonoursFoldedReload(t *testing.T) {
	hub, err := NewHub()
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	controller := newUnstartedTestController(t, hub)
	// A reload requested while startup held the lock folds into this bit.
	hub.reloadReentrant.Store(true)

	pendingReload, err := hub.startServing(
		config.Server{WSFS: config.WSFS{Enable: true}},
		controller,
		testTarget(),
	)
	if err != nil {
		t.Fatalf("start serving: %v", err)
	}
	if !pendingReload {
		t.Fatal("folded reload was not reported after startup")
	}
	if hub.reloadReentrant.Load() {
		t.Fatal("folded reload was not cleared")
	}
}

func TestHubReloadReusesStartupRegistry(t *testing.T) {
	hub, err := NewHub()
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	controller := newUnstartedTestController(t, hub)
	if _, err := hub.startServing(
		config.Server{WSFS: config.WSFS{Enable: true}},
		controller,
		testTarget(),
	); err != nil {
		t.Fatalf("start serving: %v", err)
	}
	startupRegistry := hub.wsfsRegistry.Load()
	if startupRegistry == nil {
		t.Fatal("startup did not install the session registry")
	}
	t.Cleanup(startupRegistry.Stop)
	previousServer := new(Server)
	hub.inst.Store(&instance{server: previousServer})
	hub.GetConfig = func() (config.Server, error) {
		return config.Server{
			Listener: config.Listener{
				Network: listener.SystemdSocketNetwork,
				Address: "test",
			},
			WSFS: config.WSFS{Enable: true},
		}, nil
	}

	runHubReload(t, hub)

	if got := hub.wsfsRegistry.Load(); got != startupRegistry {
		t.Fatal("reload installed a second session registry instead of reusing the startup one")
	}
	if got := hub.inst.Load().server; got == previousServer {
		t.Fatal("reload did not replace the active server")
	}
}

func TestNewServerRejectsNegativeWSFSMaxSessions(t *testing.T) {
	_, err := NewServer(config.Server{
		WSFS: config.WSFS{
			Enable:      true,
			MaxSessions: -1,
		},
	}, nil)
	if err == nil {
		t.Fatal("expected error for negative WSFS.MaxSessions")
	}
}

func TestNewServerRejectsNegativeDefaultUserMaxSessions(t *testing.T) {
	for _, proxyAuth := range []bool{false, true} {
		_, err := NewServer(config.Server{
			WSFS:      config.WSFS{DefaultUserMaxSessions: -1},
			ProxyAuth: config.ProxyAuth{Enable: proxyAuth},
		}, nil)
		if !errors.Is(err, storage.ErrNegativeMaxSessions) {
			t.Errorf("proxyAuth=%v: err = %v, want %v", proxyAuth, err, storage.ErrNegativeMaxSessions)
		}
	}
}

func TestHubReloadUserMaxSessionsAndAnonymousSharedQuota(t *testing.T) {
	dir := t.TempDir()
	hash, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}

	intPtr := func(v int) *int { return &v }
	makeConf := func(aliceLimit *int, anonLimit *int) config.Server {
		return config.Server{
			Listener: config.Listener{
				Network: listener.SystemdSocketNetwork,
				Address: "test",
			},
			WSFS: config.WSFS{
				Enable:                 true,
				MaxSessions:            10,
				DefaultUserMaxSessions: 1,
			},
			Storages: []config.Storage{
				{Id: "main", Path: dir},
			},
			Users: []config.User{
				{Name: "alice", SecretHash: string(hash), Storage: "main", MaxSessions: aliceLimit},
			},
			Anonymous: config.AnonymousUser{
				Enable:      true,
				ReadOnly:    false,
				Storage:     "main",
				MaxSessions: anonLimit,
			},
		}
	}

	hub, err := NewHub()
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	controller := newUnstartedTestController(t, hub)
	if _, err := hub.startServing(makeConf(nil, intPtr(1)), controller, testTarget()); err != nil {
		t.Fatalf("start serving: %v", err)
	}
	t.Cleanup(hub.wsfsRegistry.Load().Stop)

	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	dial := func(username, password string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hdr := http.Header{}
		if username != "" {
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			req.SetBasicAuth(username, password)
			hdr.Set("Authorization", req.Header.Get("Authorization"))
		}
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPHeader:   hdr,
			Subprotocols: []string{wsfsprotocol.WSSubprotocol},
		})
	}

	// Anonymous users share the single "<anonymous>" quota (1).
	anonConn1, _, err := dial("", "")
	if err != nil {
		t.Fatalf("anonymous dial #1: %v", err)
	}
	t.Cleanup(func() { _ = anonConn1.CloseNow() })

	if c, rsp, err := dial("", ""); err == nil {
		_ = c.CloseNow()
		t.Fatal("anonymous dial #2 unexpectedly succeeded")
	} else if rsp == nil || rsp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("anonymous dial #2 status = %v (err=%v), want 429", rsp, err)
	}

	// Alice inherits DefaultUserMaxSessions = 1.
	aliceConn1, _, err := dial("alice", "secret")
	if err != nil {
		t.Fatalf("alice dial #1: %v", err)
	}
	t.Cleanup(func() { _ = aliceConn1.CloseNow() })

	if c, rsp, err := dial("alice", "secret"); err == nil {
		_ = c.CloseNow()
		t.Fatal("alice dial #2 before reload unexpectedly succeeded")
	} else if rsp == nil || rsp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("alice dial #2 before reload status = %v (err=%v), want 429", rsp, err)
	}

	// Reload raising alice's per-user override to 2; existing session #1 must
	// still be counted, so #2 succeeds and #3 hits 429.
	hub.GetConfig = func() (config.Server, error) {
		return makeConf(intPtr(2), intPtr(1)), nil
	}
	runHubReload(t, hub)

	aliceConn2, _, err := dial("alice", "secret")
	if err != nil {
		t.Fatalf("alice dial #2 after reload: %v", err)
	}
	t.Cleanup(func() { _ = aliceConn2.CloseNow() })

	if c, rsp, err := dial("alice", "secret"); err == nil {
		_ = c.CloseNow()
		t.Fatal("alice dial #3 after reload unexpectedly succeeded")
	} else if rsp == nil || rsp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("alice dial #3 after reload status = %v (err=%v), want 429", rsp, err)
	}

	_ = anonConn1.Close(websocket.StatusNormalClosure, "done")
	_ = aliceConn1.Close(websocket.StatusNormalClosure, "done")
	_ = aliceConn2.Close(websocket.StatusNormalClosure, "done")
}

func testTarget() listener.Target {
	return listener.Target{Network: listener.SystemdSocketNetwork, Address: "test"}
}

func newUnstartedTestController(t *testing.T, hub *Hub) *listener.Controller {
	t.Helper()
	controller := listener.NewController(hub, newTestListenerSource(t))
	// Mirrors Hub.Run, which publishes the controller before startup finishes.
	hub.listenerController.Store(controller)
	t.Cleanup(func() {
		if err := controller.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown listener controller: %v", err)
		}
	})
	return controller
}

func newTestListenerSource(t *testing.T) listener.Source {
	t.Helper()
	owner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("sandbox does not permit creating sockets: %v", err)
		}
		t.Fatalf("create test listener: %v", err)
	}
	listenerFile, err := owner.(*net.TCPListener).File()
	if err != nil {
		_ = owner.Close()
		t.Fatalf("duplicate test listener: %v", err)
	}
	if err := owner.Close(); err != nil {
		_ = listenerFile.Close()
		t.Fatalf("close test listener owner: %v", err)
	}
	return listener.NewFileSource(listenerFile)
}

func newStartedTestController(t *testing.T, hub *Hub) *listener.Controller {
	t.Helper()
	controller := listener.NewController(hub, newTestListenerSource(t))
	if err := controller.Start(testTarget(), config.TLS{}); err != nil {
		t.Fatalf("start listener controller: %v", err)
	}
	t.Cleanup(func() {
		if err := controller.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown listener controller: %v", err)
		}
	})
	return controller
}
