//go:build linux

package cases

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"wsfs-core-mount-blackbox/harness"
)

func init() {
	cases = append(cases, testCase{
		name:          "reliable_rename_setxattr_after_reconnect",
		advanced:      true,
		run:           reliableRenameSetxattrAfterReconnect,
		verifyStorage: verifyStorageReliableRenameSetxattrAfterReconnect,
	})
}

// Rename and setxattr answer through the reliable response channel. Once the
// session has resumed, the channel (its entries and cursor) must still be
// usable: a lost result would otherwise leave the mount without an answer.
func reliableRenameSetxattrAfterReconnect(ctx context.Context, env *harness.Env) error {
	if env.BreakConn == nil {
		return harness.Skip("connection breaker is unavailable")
	}

	dir := filepath.Join(env.MountDir, "reliable")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	oldPath := filepath.Join(dir, "old.txt")
	newPath := filepath.Join(dir, "new.txt")
	if err := os.WriteFile(oldPath, []byte("rename me"), 0o644); err != nil {
		return err
	}

	if err := env.BreakConn(); err != nil {
		return err
	}
	if err := harness.WaitLogContains(ctx, env.MountLog, "Reconnected to server"); err != nil {
		return fmt.Errorf("wait for reconnection: %w", err)
	}

	if err := os.Rename(oldPath, newPath); err != nil {
		return fmt.Errorf("rename after reconnect: %w", err)
	}
	const value = "after-reconnect"
	if err := syscall.Setxattr(newPath, xattrTestKey, []byte(value), 0); err != nil {
		return fmt.Errorf("set xattr after reconnect: %w", err)
	}
	got := make([]byte, len(value))
	n, err := syscall.Getxattr(newPath, xattrTestKey, got)
	if err != nil {
		return fmt.Errorf("get xattr after reconnect: %w", err)
	}
	if string(got[:n]) != value {
		return fmt.Errorf("xattr = %q, want %q", got[:n], value)
	}
	return nil
}

func verifyStorageReliableRenameSetxattrAfterReconnect(_ context.Context, env *harness.Env) error {
	oldPath := filepath.Join(env.BackendDir, "reliable", "old.txt")
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		return fmt.Errorf("old path still exists after rename: %v", err)
	}
	newPath := filepath.Join(env.BackendDir, "reliable", "new.txt")
	data, err := os.ReadFile(newPath)
	if err != nil {
		return err
	}
	if string(data) != "rename me" {
		return fmt.Errorf("renamed content = %q", data)
	}
	const value = "after-reconnect"
	got := make([]byte, len(value))
	n, err := syscall.Getxattr(newPath, xattrTestKey, got)
	if err != nil {
		return fmt.Errorf("backend xattr: %w", err)
	}
	if string(got[:n]) != value {
		return fmt.Errorf("backend xattr = %q, want %q", got[:n], value)
	}
	return nil
}
