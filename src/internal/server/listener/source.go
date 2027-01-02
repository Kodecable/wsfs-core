package listener

import (
	"errors"
	"fmt"
	"io/fs"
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

func (t Target) isFilesystemUnix() bool {
	return t.Network == "unix" && t.Address != "" && t.Address[0] != '@' && t.Address[0] != 0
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
	owner, err := listenTarget(target)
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

func listenTarget(target Target) (net.Listener, error) {
	owner, err := net.Listen(target.Network, target.Address)
	if err == nil || !target.isFilesystemUnix() || !isAddrInUse(err) {
		return owner, err
	}

	info, statErr := os.Lstat(target.Address)
	if statErr != nil || info.Mode().Type() != fs.ModeSocket {
		return nil, err
	}
	if removeErr := os.Remove(target.Address); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return nil, fmt.Errorf("remove existing unix socket %q: %w", target.Address, removeErr)
	}
	return net.Listen(target.Network, target.Address)
}

func sameFilesystemUnixPath(a, b Target) bool {
	if !a.isFilesystemUnix() || !b.isFilesystemUnix() {
		return false
	}
	infoA, errA := os.Lstat(a.Address)
	if errA != nil {
		return false
	}
	infoB, errB := os.Lstat(b.Address)
	if errB != nil {
		return false
	}
	return os.SameFile(infoA, infoB)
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
