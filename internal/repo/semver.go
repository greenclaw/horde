package repo

import (
	"regexp"
	"strconv"
	"strings"
)

// SemverRe is a release tag: vX.Y.Z and nothing else.
var SemverRe = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// semverNumRe matches the X.Y.Z numbers after a release tag prefix.
var semverNumRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// Semver is a parsed release tag; compare with Greater, never by bytes (v0.1.100 sorts before v0.1.37).
type Semver struct{ Major, Minor, Patch int }

// ParseSemver parses a vX.Y.Z release tag.
func ParseSemver(s string) (Semver, bool) {
	return ParseSemverPrefix(s, "v")
}

// ParseSemverPrefix parses a <prefix>X.Y.Z release tag (prefix must be non-empty).
func ParseSemverPrefix(s, prefix string) (Semver, bool) {
	if prefix == "" {
		return Semver{}, false
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(s), prefix)
	if !ok {
		return Semver{}, false
	}
	m := semverNumRe.FindStringSubmatch(rest)
	if m == nil {
		return Semver{}, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return Semver{}, false
	}
	return Semver{maj, min, pat}, true
}

func (a Semver) Greater(b Semver) bool {
	if a.Major != b.Major {
		return a.Major > b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor > b.Minor
	}
	return a.Patch > b.Patch
}

// HighestSemver returns the highest vX.Y.Z tag among the newline-separated lines, or "".
func HighestSemver(lines string) string {
	return HighestSemverPrefix(lines, "v")
}

// HighestSemverPrefix returns the highest <prefix>X.Y.Z tag among the newline-separated lines, or "".
func HighestSemverPrefix(lines, prefix string) string {
	var best Semver
	found := ""
	for _, line := range strings.Split(lines, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := ParseSemverPrefix(line, prefix); ok && (found == "" || v.Greater(best)) {
			best, found = v, line
		}
	}
	return found
}
