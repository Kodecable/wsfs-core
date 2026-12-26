package storage

import (
	"errors"
	"testing"
	"wsfs-core/internal/server/config"
)

func intPtr(v int) *int {
	return &v
}

func TestNewUsersMaxSessionsResolution(t *testing.T) {
	dir := t.TempDir()
	conf := config.Server{
		WSFS: config.WSFS{
			Enable:                 true,
			DefaultUserMaxSessions: 4,
		},
		Storages: []config.Storage{
			{Id: "main", Path: dir},
		},
		Users: []config.User{
			{Name: "inherited", Storage: "main"},
			{Name: "custom", Storage: "main", MaxSessions: intPtr(2)},
			{Name: "unlimited", Storage: "main", MaxSessions: intPtr(0)},
		},
		Anonymous: config.AnonymousUser{
			Enable:  true,
			Storage: "main",
		},
	}

	users, anon, err := NewUsers(conf, "anonymous")
	if err != nil {
		t.Fatalf("NewUsers: %v", err)
	}

	if got := users["inherited"].MaxSessions; got != 4 {
		t.Errorf("inherited.MaxSessions = %d, want 4", got)
	}
	if got := users["custom"].MaxSessions; got != 2 {
		t.Errorf("custom.MaxSessions = %d, want 2", got)
	}
	if got := users["unlimited"].MaxSessions; got != 0 {
		t.Errorf("unlimited.MaxSessions = %d, want 0", got)
	}
	if anon == nil {
		t.Fatal("anonymous user is nil")
	}
	if got := anon.MaxSessions; got != 4 {
		t.Errorf("anonymous.MaxSessions = %d, want 4", got)
	}

	conf.Anonymous.MaxSessions = intPtr(0)
	_, anon, err = NewUsers(conf, "anonymous")
	if err != nil {
		t.Fatalf("NewUsers with anonymous override: %v", err)
	}
	if got := anon.MaxSessions; got != 0 {
		t.Errorf("anonymous.MaxSessions override = %d, want 0", got)
	}
}

func TestNewUsersRejectsNegativeMaxSessions(t *testing.T) {
	dir := t.TempDir()
	base := func() config.Server {
		return config.Server{
			Storages: []config.Storage{{Id: "main", Path: dir}},
			Users:    []config.User{{Name: "alice", Storage: "main"}},
		}
	}

	t.Run("negative user override", func(t *testing.T) {
		c := base()
		c.Users[0].MaxSessions = intPtr(-1)
		if _, _, err := NewUsers(c, "anonymous"); err == nil {
			t.Fatal("expected error for negative user MaxSessions")
		}
	})

	t.Run("negative anonymous override", func(t *testing.T) {
		c := base()
		c.Anonymous = config.AnonymousUser{
			Enable:      true,
			Storage:     "main",
			MaxSessions: intPtr(-1),
		}
		if _, _, err := NewUsers(c, "anonymous"); err == nil {
			t.Fatal("expected error for negative anonymous MaxSessions")
		}
	})
}

func TestNewUsersUsesSharedValidation(t *testing.T) {
	dir := t.TempDir()

	if _, _, err := NewUsers(config.Server{
		Storages: []config.Storage{{Id: "main", Path: ""}},
	}, "anonymous"); !errors.Is(err, ErrEmptyStoragePath) {
		t.Errorf("empty storage path error = %v, want %v", err, ErrEmptyStoragePath)
	}

	if _, _, err := NewUsers(config.Server{
		Storages: []config.Storage{{Id: "main", Path: dir}},
		Users:    []config.User{{Name: "bad\nname", Storage: "main"}},
	}, "anonymous"); !errors.Is(err, ErrInvalidUsername) {
		t.Errorf("control-char username error = %v, want %v", err, ErrInvalidUsername)
	}
}
