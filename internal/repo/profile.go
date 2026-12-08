package repo

import (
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

func Unquote(v string) string {
	if len(v) >= 2 && strings.ContainsRune("\"'`", rune(v[0])) && v[len(v)-1] == v[0] {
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
