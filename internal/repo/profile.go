package repo

import (
	"os/exec"
	"path"
	"regexp"
	"strings"
)

var CommentRe = regexp.MustCompile(`\s*<!--.*-->\s*$`)

// ProfileLine is the first profile line that starts with key, after any indent and list marker.
func ProfileLine(data []byte, key string) (string, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if len(line) > 1 && strings.ContainsRune("-*+", rune(line[0])) && line[1] == ' ' {
			line = strings.TrimSpace(line[2:])
		}
		if strings.HasPrefix(line, key) {
			return line, true
		}
	}
	return "", false
}

// ProfileValue strips a value's HTML comment and quotes; none and TODO mean no value.
func ProfileValue(v string) string {
	v = Unquote(strings.TrimSpace(CommentRe.ReplaceAllString(strings.TrimSpace(v), "")))
	if strings.EqualFold(v, "none") || strings.HasPrefix(v, "TODO") {
		return ""
	}
	return v
}

// Unquote drops one pair of quotes around the whole value; a value that holds the same quote inside ("a" && b "c") is
// not one quoted text and stays as it is.
func Unquote(v string) string {
	if len(v) >= 2 && strings.ContainsRune("\"'`", rune(v[0])) && strings.IndexByte(v[1:], v[0]) == len(v)-2 {
		return strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

func ParsePostAcceptPaths(data []byte) []string {
	line, _ := ProfileLine(data, "Post-accept paths")
	_, v, _ := strings.Cut(line, ":")
	var globs []string
	for _, part := range strings.Split(ProfileValue(v), ",") {
		if p := Unquote(strings.TrimSpace(part)); p != "" {
			globs = append(globs, p)
		}
	}
	return globs
}

// MatchPostAcceptGlob reports whether filePath matches pat under the Post-accept paths rules:
// "dir/**" matches every path under dir; any other pattern is matched with path.Match against the whole path.
func MatchPostAcceptGlob(pat, filePath string) bool {
	if strings.HasSuffix(pat, "/**") {
		return strings.HasPrefix(filePath, strings.TrimSuffix(pat, "**"))
	}
	ok, err := path.Match(pat, filePath)
	return err == nil && ok
}

// PostAcceptOutside is the first of files that matches none of globs, "" when every one matches.
func PostAcceptOutside(files, globs []string) string {
	for _, f := range files {
		matched := false
		for _, g := range globs {
			if MatchPostAcceptGlob(g, f) {
				matched = true
				break
			}
		}
		if !matched {
			return f
		}
	}
	return ""
}

// PostAcceptOnly reports whether a review of from still holds for to in the repository at dir: globs is not empty,
// from is to or an ancestor of it, and every commit of from..to is a non-merge commit whose changed paths all match
// globs. Each commit is read on its own, so a code change a later commit undoes still counts. A git error is false.
func PostAcceptOnly(dir, from, to string, globs []string) bool {
	if len(globs) == 0 || from == "" || to == "" {
		return false
	}
	if exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", from, to).Run() != nil {
		return false
	}
	if merges, err := GitOut("-C", dir, "rev-list", "--merges", from+".."+to); err != nil || merges != "" {
		return false
	}
	out, err := exec.Command("git", "-C", dir, "log", "--format=", "--name-only", "-z", "--no-renames", "--ignore-submodules=none", from+".."+to).Output()
	if err != nil {
		return false
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return PostAcceptOutside(files, globs) == ""
}
