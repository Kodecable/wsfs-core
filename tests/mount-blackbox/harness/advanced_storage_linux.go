//go:build linux

package harness

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const advancedBtrfsImageSize = 256 << 20

type btrfsStorage struct {
	sudoPath  string
	rootDir   string
	imagePath string
	mountPath string
	mounted   bool
	prepared  bool
}

func newAdvancedStorage(workRoot, sudoPath string) (advancedStorage, error) {
	rootDir, err := os.MkdirTemp(workRoot, "advanced-storage-")
	if err != nil {
		return nil, fmt.Errorf("create advanced storage directory: %w", err)
	}
	return &btrfsStorage{
		sudoPath:  sudoPath,
		rootDir:   rootDir,
		imagePath: filepath.Join(rootDir, "storage.btrfs.img"),
		mountPath: filepath.Join(rootDir, "storage"),
	}, nil
}

func (s *btrfsStorage) Prepare() error {
	if err := createBtrfsImage(s.imagePath); err != nil {
		return err
	}
	if err := os.MkdirAll(s.mountPath, 0o755); err != nil {
		return fmt.Errorf("create Btrfs mount directory: %w", err)
	}
	if err := runCommand(exec.Command("mkfs.btrfs", s.imagePath), []string{"mkfs.btrfs", s.imagePath}); err != nil {
		return err
	}
	if err := s.runPrivileged("mount", "-t", "btrfs", "-o", "loop", s.imagePath, s.mountPath); err != nil {
		return err
	}
	s.mounted = true
	owner := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	if err := s.runPrivileged("chown", owner, s.mountPath); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.mountPath, "cases"), 0o755); err != nil {
		return fmt.Errorf("create Btrfs case directory: %w", err)
	}
	s.prepared = true
	return nil
}

func createBtrfsImage(path string) error {
	if _, err := os.Lstat(path); err == nil {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove existing Btrfs image: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect Btrfs image: %w", err)
	}

	image, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("create Btrfs image: %w", err)
	}
	if err := image.Truncate(advancedBtrfsImageSize); err != nil {
		_ = image.Close()
		return fmt.Errorf("size Btrfs image: %w", err)
	}
	if err := image.Close(); err != nil {
		return fmt.Errorf("close Btrfs image: %w", err)
	}
	return nil
}

func (s *btrfsStorage) CaseDir(name string) (string, error) {
	if !s.prepared {
		return "", errors.New("advanced storage is not prepared")
	}
	if name == "" || filepath.Base(name) != name {
		return "", fmt.Errorf("invalid case directory name %q", name)
	}
	dir := filepath.Join(s.mountPath, "cases", name)
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("reset advanced case directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create advanced case directory: %w", err)
	}
	return dir, nil
}

func (s *btrfsStorage) ArtifactDir() string {
	return s.rootDir
}

func (s *btrfsStorage) Close(preserve bool) error {
	var errs []error
	if s.mounted {
		if err := s.runPrivileged("umount", s.mountPath); err != nil {
			errs = append(errs, err)
		} else {
			s.mounted = false
		}
	}
	if !s.mounted && !preserve {
		if err := os.RemoveAll(s.rootDir); err != nil {
			errs = append(errs, fmt.Errorf("remove advanced storage directory: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (s *btrfsStorage) runPrivileged(command string, args ...string) error {
	argv := append([]string{command}, args...)
	cmd := exec.Command(command, args...)
	if os.Geteuid() != 0 {
		cmd = exec.Command(s.sudoPath, append([]string{"--"}, argv...)...)
	}
	return runCommand(cmd, argv)
}

func runCommand(cmd *exec.Cmd, argv []string) error {
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("command %q: %w", strings.Join(argv, " "), err)
	}
	return nil
}
