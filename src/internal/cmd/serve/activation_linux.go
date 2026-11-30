package serve

import (
	"fmt"
	"os"
	"wsfs-core/internal/server/config"
	"wsfs-core/internal/server/listener"

	"github.com/coreos/go-systemd/v22/activation"
)

func consumeActivatedListener(listenerConfig config.Listener) (listener.Source, error) {
	return takeActivatedSource(listenerConfig, activation.Files(true))
}

func takeActivatedSource(listenerConfig config.Listener, files []*os.File) (listener.Source, error) {
	closeFiles := func() {
		for _, file := range files {
			_ = file.Close()
		}
	}

	listenerTarget := listener.Target{
		Network: listenerConfig.Network,
		Address: listenerConfig.Address,
	}
	if !listenerTarget.IsSystemdSocket() {
		if len(files) != 0 {
			closeFiles()
			return nil, fmt.Errorf(
				"received %d systemd socket descriptors for listener network %q",
				len(files),
				listenerTarget.Network,
			)
		}
		return nil, nil
	}

	if len(files) != 1 {
		closeFiles()
		return nil, fmt.Errorf("systemd socket listener requires exactly one descriptor, received %d", len(files))
	}
	file := files[0]
	if listenerTarget.Address != "" && file.Name() != listenerTarget.Address {
		closeFiles()
		return nil, fmt.Errorf(
			"systemd socket descriptor %q does not match configured name %q",
			file.Name(),
			listenerTarget.Address,
		)
	}

	return listener.NewFileSource(file), nil
}
