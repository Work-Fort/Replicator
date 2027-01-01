package config

import (
	"runtime"
	"runtime/debug"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Build describes this binary: the build version it was given, and what the
// Go toolchain recorded when it built it.
func Build(version string) domain.BuildInfo {
	b := domain.BuildInfo{Version: version, GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return b
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Revision = s.Value
		case "vcs.modified":
			b.Modified = s.Value == "true"
		}
	}
	return b
}
