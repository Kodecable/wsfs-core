package listener

import (
	"errors"
	"fmt"
	"net"
	"os"
)

const SystemdSocketNetwork = "systemd_socket"

// Target identifies the non-TLS part of a listener configuration.
type Target struct {
	Network string
	Address string
}

func (t Target) IsSystemdSocket() bool {
	return t.Network == SystemdSocketNetwork
}

// Source owns a listening socket and creates an independent listener for each
// serving generation.
type Source interface {
	NewListener() (net.Listener, error)
	Close() error
}

type fileBackedListener interface {
	net.Listener
	File() (*os.File, error)
}

type networkSource struct {
	owner fileBackedListener
}

func newNetworkSource(target Target) (Source, error) {
	owner, err := net.Listen(target.Network, target.Address)
	if err != nil {
		return nil, err
	}

	fileOwner, ok := owner.(fileBackedListener)
	if !ok {
		_ = owner.Close()
		return nil, fmt.Errorf("listener for network %q cannot be duplicated", target.Network)
	}

	return &networkSource{owner: fileOwner}, nil
}

func (s *networkSource) NewListener() (net.Listener, error) {
	file, err := s.owner.File()
	if err != nil {
		return nil, err
	}
	defer file.Close()

	return net.FileListener(file)
}

func (s *networkSource) Close() error {
	return s.owner.Close()
}

type fileSource struct {
	file *os.File
}

// NewFileSource transfers ownership of file to the returned Source.
func NewFileSource(file *os.File) Source {
	return &fileSource{file: file}
}

func (s *fileSource) NewListener() (net.Listener, error) {
	if s.file == nil {
		return nil, errors.New("listener file is nil")
	}
	return net.FileListener(s.file)
}

func (s *fileSource) Close() error {
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}
