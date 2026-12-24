package digest

// Which side of the work/personal boundary something is on. The boundary is $HOME/work.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
)

var (
	// a Claude temp dir, and the component under it: the encoded cwd of the session that owns it
	tempCwdRe = regexp.MustCompile(`^(?:/private)?/tmp/claude-[0-9]+/([^/]+)`)
)

func sideOf(work bool) string {
	if work {
		return "work"
	}
	return "personal"
}

// atOrBelow compares two cleaned paths without regard to case.
func atOrBelow(path, dir string) bool {
	path, dir = strings.ToLower(path), strings.ToLower(dir)
	return path == dir || strings.HasPrefix(path, dir+"/")
}

// isWork says whether an absolute directory is on the work side, as written or with symlinks resolved. A path that
// is not absolute is on neither side: the caller skips it.
func isWork(home, path string) bool {
	if path == "" {
		return false
	}
	work := filepath.Join(home, "work")
	return atOrBelow(filepath.Clean(path), work) || atOrBelow(repo.Canon(path), repo.Canon(work))
}

// hiddenText stands for a line of the personal output that names a path under $HOME/work.
const hiddenText = "[hidden: refers to the work side]"

// workPathRe matches $HOME/work in a text, written out or from ~, $HOME or ${HOME}. A sibling such as
// $HOME/work-tools matches too: hiding too much is the safe direction.
func workPathRe(home string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:` + regexp.QuoteMeta(filepath.Clean(home)) + `|~|\$HOME|\$\{HOME\})/work\b`)
}

// shown is the one function every string of the output passes through: on the personal side each line that names
// a work path is replaced.
func (d *digest) shown(s string) string {
	if d.hide == nil {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if d.hide.MatchString(line) {
			lines[i] = hiddenText
		}
	}
	return strings.Join(lines, "\n")
}

// A text above clipLimit bytes is first cut there, so that masking it stays cheap; the last clipTail bytes of that
// cut are dropped with it: a secret or a path split at the border lies in them.
const (
	clipLimit = 64 << 10
	clipTail  = 4 << 10
)

// workMark is the bare work path that stands for a text whose own marker a mask took away.
const workMark = "~/work"

// maskHiding masks secrets with mask and keeps every work path detectable: a value can end inside a path (at a quote
// or a space) and take its marker with it, leaving the rest of the path readable, on this line or a later one. A text
// that loses a marker to the mask becomes a bare work path, which every later check hides. A nil hide hides nothing.
func maskHiding(mask func(string) string, hide *regexp.Regexp, s string) string {
	masked := mask(s)
	if hide != nil && len(hide.FindAllString(masked, -1)) < len(hide.FindAllString(s, -1)) {
		return workMark
	}
	return masked
}

// clip is the one way a text of the digest is shortened to n characters: work paths are looked for and secrets
// masked first, so that the cut cannot leave a part of either that no longer reads as one. The text is hidden whole
// when a work path starts in the part that would be printed. A nil hide hides nothing.
func clip(hide *regexp.Regexp, s string, n int) string { return clipWith(maskSecrets, hide, s, n) }

// keyLabel is the printed name of a group: prefix and s cut to n. It keeps a plain word after "name: " (maskLabel),
// which in a hook's reason is its wording. A hidden name loses the prefix too.
func keyLabel(hide *regexp.Regexp, prefix, s string, n int) string {
	if c := clipWith(maskLabel, hide, s, n); c != hiddenText {
		return prefix + c
	}
	return hiddenText
}

func clipWith(mask func(string) string, hide *regexp.Regexp, s string, n int) string {
	long := len(s) > clipLimit
	if long {
		s = s[:clipLimit]
	}
	masked := maskHiding(mask, hide, s)
	if long && masked != workMark { // the mark has no tail to drop
		masked = strings.ToValidUTF8(masked[:max(0, len(masked)-clipTail)], "")
	}
	// asked before and after masking: a mask can take the path's marker away, or bring a later path into reach
	for _, text := range []string{s, masked} {
		if hide == nil {
			break
		}
		if m := hide.FindStringIndex(text); m != nil && m[0] < len(repo.FirstRunes(text, n)) {
			return repo.FirstRunes(hiddenText, n)
		}
	}
	return repo.OneLine(masked, n)
}

// showAll passes every exported string under v through shown, map keys included, so that no field can be forgotten.
// Keys that become equal are numbered, so that no entry is lost.
func (d *digest) showAll(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(d.shown(v.String()))
	case reflect.Pointer:
		d.showAll(v.Elem())
	case reflect.Slice:
		for i := range v.Len() {
			d.showAll(v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				d.showAll(v.Field(i))
			}
		}
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		out := reflect.MakeMapWithSize(v.Type(), len(keys))
		for _, k := range keys {
			value := reflect.New(v.Type().Elem()).Elem()
			value.Set(v.MapIndex(k))
			d.showAll(value)
			base := d.shown(k.String())
			key := reflect.ValueOf(base)
			for n := 2; out.MapIndex(key).IsValid(); n++ {
				key = reflect.ValueOf(fmt.Sprintf("%s (%d)", base, n))
			}
			out.SetMapIndex(key, value)
		}
		v.Set(out)
	}
}

// workRule is the side rule for transcripts (counting spec rev 2, "Files").
type workRule struct {
	dir     string         // $HOME/work
	encoded string         // $HOME/work/ as Claude Code encodes a path, lower case
	inTemp  *regexp.Regexp // that name inside the name of a temp dir's project folder
}

func newWorkRule(home string) workRule {
	encoded := strings.ToLower(repo.ProjectDirName(filepath.Clean(home) + "/work/"))
	return workRule{
		dir:     filepath.Join(home, "work"),
		encoded: encoded,
		inTemp:  regexp.MustCompile(`claude-[0-9]+(?:-.*)?` + regexp.QuoteMeta("-"+encoded)),
	}
}

// cwd decides by the working directory a transcript records.
func (r workRule) cwd(cwd string) bool {
	cwd = filepath.Clean(cwd)
	if atOrBelow(cwd, r.dir) {
		return true
	}
	m := tempCwdRe.FindStringSubmatch(strings.ToLower(cwd))
	return m != nil && strings.HasPrefix(m[1], r.encoded)
}

// folder decides by the name of the project folder, for a transcript that records no working directory.
// ponytail: the name cannot tell $HOME/work/x from $HOME/work-x.
func (r workRule) folder(name string) bool {
	name = strings.ToLower(name)
	return strings.HasPrefix(name, r.encoded) || r.inTemp.MatchString(name)
}

// firstCwd is the first string cwd among a transcript's rows; the file is read no further than that row.
func firstCwd(path string, buf []byte) (cwd string, found bool, err error) {
	err = repo.EachLine(path, buf, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"cwd"`)) {
			return true
		}
		var row map[string]any
		if json.Unmarshal(line, &row) == nil {
			cwd, found = row["cwd"].(string)
		}
		return !found
	})
	return cwd, found, err
}
