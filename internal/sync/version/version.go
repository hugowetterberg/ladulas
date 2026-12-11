// Package version reports the version of the running ladulas-sync binary.
package version

import "runtime/debug"

// Version is set with -ldflags "-X github.com/hugowetterberg/ladulas/internal/sync/version.Version=v1.2.3"
// for releases. Otherwise it is taken from the build info.
var Version = ""

// Get returns the binary's version: the release version, the module
// version, or the VCS revision, in that order of preference.
func Get() string {
	if Version != "" {
		return Version
	}

	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}

	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}

	var rev, dirty string

	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}

	if rev == "" {
		return "devel"
	}

	return "devel-" + rev[:min(len(rev), 12)] + dirty
}
