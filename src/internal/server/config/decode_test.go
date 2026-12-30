package config

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestDecodeRejectsOutOfRangeLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.toml")
	for _, field := range []string{
		"WSFS.MaxSessions", "WSFS.DefaultUserMaxSessions",
		"WSFS.LockWaitLimit", "WSFS.LockSlowThresholdMs", "WSFS.LockSlowIntervalMs",
		"Anonymous.MaxSessions", "[[Users]]\nMaxSessions",
	} {
		for _, value := range []string{"-1", "4294967296"} {
			if err := os.WriteFile(path, []byte(field+" = "+value), 0600); err != nil {
				t.Fatal(err)
			}
			if err := Decode(&Server{}, path); err == nil {
				t.Errorf("accepted %s = %s", field, value)
			}
		}
	}
}

func TestDecodeUint32Limits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.toml")
	const data = `
[WSFS]
MaxSessions = 4294967295
DefaultUserMaxSessions = 4294967295
LockWaitLimit = 4294967295
LockSlowThresholdMs = 4294967295
LockSlowIntervalMs = 4294967295
[Anonymous]
MaxSessions = 4294967295
[[Users]]
MaxSessions = 4294967295
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var c Server
	if err := Decode(&c, path); err != nil {
		t.Fatal(err)
	}
	w := c.WSFS
	if w.MaxSessions != math.MaxUint32 || w.DefaultUserMaxSessions != math.MaxUint32 ||
		w.LockWaitLimit != math.MaxUint32 || w.LockSlowThresholdMs != math.MaxUint32 || w.LockSlowIntervalMs != math.MaxUint32 {
		t.Errorf("unexpected WSFS limits: %+v", w)
	}
	if c.Anonymous.MaxSessions == nil || *c.Anonymous.MaxSessions != math.MaxUint32 ||
		len(c.Users) != 1 || c.Users[0].MaxSessions == nil || *c.Users[0].MaxSessions != math.MaxUint32 {
		t.Error("expected maximum uint32 for anonymous and user limits")
	}
}

func TestReDecodeStartsFromDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.toml")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`
NoIndex = false
ServerHeader = "first"
[Webdav]
Enable = false
[[Users]]
Name = "alice"
`)
	old := Default
	if err := Decode(&old, path); err != nil {
		t.Fatal(err)
	}

	write("")
	reset, err := ReDecode(&old)
	if err != nil {
		t.Fatal(err)
	}
	if reset.NoIndex != Default.NoIndex || reset.Webdav.Enable != Default.Webdav.Enable ||
		reset.ServerHeader != nil || len(reset.Users) != 0 {
		t.Errorf("removed options retained after reload: %+v", reset)
	}

	write(`
ServerHeader = "second"
[[Users]]
Name = "bob"
`)
	updated, err := ReDecode(&old)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ServerHeader == nil || *updated.ServerHeader != "second" || len(updated.Users) != 1 || updated.Users[0].Name != "bob" {
		t.Errorf("unexpected reloaded config: %+v", updated)
	}
	if old.ServerHeader == nil || *old.ServerHeader != "first" || len(old.Users) != 1 || old.Users[0].Name != "alice" {
		t.Error("reload modified the original config")
	}
}
