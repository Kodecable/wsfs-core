//go:build !linux

package serve

import (
	"fmt"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/listener"
)

func consumeActivatedListener(listenerConfig config.Listener) (listener.Source, error) {
	listenerTarget := listener.Target{
		Network: listenerConfig.Network,
		Address: listenerConfig.Address,
	}
	if listenerTarget.IsSystemdSocket() {
		return nil, fmt.Errorf("listener network %q is only supported on Linux", listenerTarget.Network)
	}
	return nil, nil
}
