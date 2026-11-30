package server

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/listener"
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
