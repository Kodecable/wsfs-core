package version

import (
	"runtime/debug"
	"testing"
)

func TestDetectVersion(t *testing.T) {
	info := &debug.BuildInfo{}
	if got := detectVersion(nil); got != "unknown" {
		t.Errorf("no build info: %q", got)
	}
	if got := detectVersion(info); got != "source" {
		t.Errorf("empty build info: %q", got)
	}
	info.Main.Version = "(devel)"
	info.Settings = []debug.BuildSetting{{Key: "vcs.revision", Value: "1234567890abcdef"}}
	if got := detectVersion(info); got != "commit.1234567890ab" {
		t.Errorf("revision: %q", got)
	}
	info.Settings = append(info.Settings, debug.BuildSetting{Key: "vcs.modified", Value: "true"})
	if got := detectVersion(info); got != "commit.1234567890ab+dirty" {
		t.Errorf("dirty revision: %q", got)
	}
	info.Main.Version = "v1.2.3"
	if got := detectVersion(info); got != "v1.2.3" {
		t.Errorf("module version: %q", got)
	}
}
