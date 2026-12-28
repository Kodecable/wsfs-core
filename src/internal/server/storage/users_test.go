package storage

import (
	"errors"
	"testing"
	"wsfs-core/internal/server/config"
)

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
			{Name: "custom", Storage: "main", MaxSessions: new(uint32(2))},
			{Name: "unlimited", Storage: "main", MaxSessions: new(uint32(0))},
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

	conf.Anonymous.MaxSessions = new(uint32(0))
	_, anon, err = NewUsers(conf, "anonymous")
	if err != nil {
		t.Fatalf("NewUsers with anonymous override: %v", err)
	}
	if got := anon.MaxSessions; got != 0 {
		t.Errorf("anonymous.MaxSessions override = %d, want 0", got)
	}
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
