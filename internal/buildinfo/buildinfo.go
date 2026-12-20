// Package buildinfo holds what the build stamps into the binary; every package may read it.
package buildinfo

import "runtime/debug"

// Version is the git tag or describe string the binary was built from (-ldflags "-X github.com/greenclaw/horde/internal/buildinfo.Version=<tag>").
var Version = ""

// Commit is the commit the binary was built from (-ldflags "-X github.com/greenclaw/horde/internal/buildinfo.Commit=<sha>").
// A build without it (go install) has the module version there instead: a tag, or a pseudo-version, which ends in the commit.
var Commit = "unknown"

func init() {
	if info, ok := debug.ReadBuildInfo(); ok && Commit == "unknown" {
		Commit = moduleVersion(info)
	}
}

// moduleVersion is the main module's version as the go command recorded it, "unknown" without one.
func moduleVersion(info *debug.BuildInfo) string {
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	return "unknown"
}
