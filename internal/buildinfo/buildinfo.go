// Package buildinfo holds what the build stamps into the binary; every package may read it.
package buildinfo

// Version is the git tag or describe string the binary was built from (-ldflags "-X github.com/greenclaw/horde/internal/buildinfo.Version=<tag>").
var Version = ""

// Commit is the commit the binary was built from (-ldflags "-X github.com/greenclaw/horde/internal/buildinfo.Commit=<sha>").
var Commit = "unknown"
