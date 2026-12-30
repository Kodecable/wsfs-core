package version

import "runtime/debug"

var (
	Version = "source"
	Build   = ""
)

func init() {
	if Version == "" {
		info, _ := debug.ReadBuildInfo()
		Version = detectVersion(info)
	}
}

func detectVersion(info *debug.BuildInfo) string {
	if info == nil {
		return "unknown"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var revision, suffix string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				suffix = "+dirty"
			}
		}
	}
	if revision == "" {
		return "source"
	}
	return "commit." + revision[:min(12, len(revision))] + suffix
}
