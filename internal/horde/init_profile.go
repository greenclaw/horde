package horde

// What horde init derives for a new profile.md that deriveLines does not hold itself: the repository facts it reads
// and the terminal questions.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"horde/internal/repo"
)

// todoLineRe finds a profile line whose value still starts with TODO.
var todoLineRe = regexp.MustCompile("(?m)^[A-Za-z][^:\n]*: TODO")

// derivedFor is the derived line for a template line whose key is d.key or starts with d.key and a space.
func derivedFor(line string, lines []derived) (derived, bool) {
	if !profileKeyRe.MatchString(line) {
		return derived{}, false
	}
	key := line[:strings.IndexByte(line, ':')]
	for _, d := range lines {
		if key == d.key || strings.HasPrefix(key, d.key+" ") {
			return d, true
		}
	}
	return derived{}, false
}

// safeName says whether a name read from disk may go into a profile value, comment or prompt: valid UTF-8 with no
// control character, C1 included (a newline would start a profile line of its own, U+009B starts a terminal
// sequence), no HTML comment delimiter, and none of the list separator and glob characters , * ? [ (a list item
// must name only itself).
func safeName(s string) bool {
	if !utf8.ValidString(s) || strings.ContainsAny(s, ",*?[") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return !strings.Contains(s, "<!--") && !strings.Contains(s, "-->")
}

// gitZ runs a NUL-separated git listing in root and returns its entries; nil when git cannot.
func gitZ(root string, args ...string) ([]string, error) {
	out, err := repo.GitOut(append([]string{"-C", root}, args...)...)
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, e := range strings.Split(out, "\x00") {
		if e != "" {
			entries = append(entries, e)
		}
	}
	return entries, nil
}

// trackedFiles lists the repository's tracked paths, raw; nil when git cannot.
func trackedFiles(root string) []string {
	files, _ := gitZ(root, "ls-files", "-z")
	return files
}

// migrationDirs are the distinct directories named migrations or alembic on tracked paths, in path order.
func migrationDirs(tracked []string) []string {
	var dirs []string
	seen := map[string]bool{}
	for _, p := range tracked {
		if !safeName(p) {
			continue
		}
		parts := strings.Split(p, "/")
		for i := 0; i < len(parts)-1; i++ {
			if parts[i] != "migrations" && parts[i] != "alembic" {
				continue
			}
			if d := strings.Join(parts[:i+1], "/"); !seen[d] {
				seen[d] = true
				dirs = append(dirs, d)
			}
			break
		}
	}
	return dirs
}

// shipCandidates are the executable regular files matching .claude/scripts/ship* or scripts/ship*, which a person
// may name as the ship command (never the derived value: a ship command is a full invocation); hasOrigin says whether
// the repository has an origin remote.
func shipCandidates(root string) (candidates []string, hasOrigin bool) {
	_, err := repo.GitOut("-C", root, "remote", "get-url", "origin")
	hasOrigin = err == nil
	for _, pattern := range []string{".claude/scripts/ship*", "scripts/ship*"} {
		matches, _ := filepath.Glob(filepath.Join(root, pattern))
		sort.Strings(matches)
		for _, m := range matches {
			rel, _ := filepath.Rel(root, m)
			if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 && safeName(rel) {
				candidates = append(candidates, filepath.ToSlash(rel))
			}
		}
	}
	return candidates, hasOrigin
}

// docsLike says whether a top-level entry goes to Open dirs: docs, .horde, .planning, .claude, and *.md and LICENSE*
// only when they are regular files; every other entry is code (fail closed).
func docsLike(name string, isFile bool) bool {
	switch name {
	case "docs", ".horde", ".planning", ".claude":
		return true
	}
	return isFile && (strings.HasSuffix(name, ".md") || strings.HasPrefix(name, "LICENSE"))
}

// topLevelSplit splits the tracked top-level entries into Code dirs and Open dirs, the entry type from git ls-tree
// (only a regular-file blob is a file); before the first commit it takes the entries on disk minus .git and what git
// ignores (node_modules, .venv), the type from lstat. A name safeName refuses is left out, so horde beck's coverage
// check names it. .horde is always open and first.
func topLevelSplit(root string) (code, open []string) {
	type entry struct {
		name   string
		isFile bool
	}
	var entries []entry
	if tree, err := gitZ(root, "ls-tree", "-z", "HEAD"); err == nil {
		for _, e := range tree {
			meta, name, _ := strings.Cut(e, "\t")
			mode, _, _ := strings.Cut(meta, " ")
			entries = append(entries, entry{name, mode == "100644" || mode == "100755"})
		}
	} else if paths, err := gitZ(root, "ls-files", "-z", "-co", "--exclude-standard", "--directory"); err == nil {
		seen := map[string]bool{}
		for _, p := range paths {
			n, _, _ := strings.Cut(p, "/")
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			st, err := os.Lstat(filepath.Join(root, n))
			entries = append(entries, entry{n, err == nil && st.Mode().IsRegular()})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	}
	open = []string{".horde"}
	for _, e := range entries {
		switch {
		case !safeName(e.name) || e.name == ".horde":
		case docsLike(e.name, e.isFile):
			open = append(open, e.name)
		default:
			code = append(code, e.name)
		}
	}
	return code, open
}

// listValue joins names for a profile list so that it never starts with TODO, which every reader takes as unfilled:
// names starting with TODO go last, and a list of nothing else gets its first name in backticks (profileList trims
// them).
func listValue(names []string) string {
	var head, todo []string
	for _, n := range names {
		if strings.HasPrefix(n, "TODO") {
			todo = append(todo, n)
		} else {
			head = append(head, n)
		}
	}
	if len(head) == 0 && len(todo) > 0 {
		todo[0] = "`" + todo[0] + "`"
	}
	return strings.Join(append(head, todo...), ", ")
}

// reviewerStandard is the first of .claude/*guide*.md and CLAUDE.md in root, else none.
func reviewerStandard(root string) string {
	matches, _ := filepath.Glob(filepath.Join(root, ".claude", "*guide*.md"))
	sort.Strings(matches)
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() && safeName(filepath.Base(m)) {
			return ".claude/" + filepath.Base(m)
		}
	}
	if repo.FileExists(filepath.Join(root, "CLAUDE.md")) {
		return "CLAUDE.md"
	}
	return "none"
}

// isTerminal says whether f is a terminal: a character device other than the null device, which is one too.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && !os.SameFile(st, null)
}

// askProfile asks for each derived line in the template's order, showing the default and its reason: an empty answer
// confirms it, any text replaces it. At the end of in (Ctrl-D) a typed partial line still counts; every line not
// answered stays unconfirmed and keeps its derived marker.
func askProfile(in io.Reader, out io.Writer, tmpl string, lines []derived) []derived {
	r := bufio.NewReader(in)
	eof := false
	var answers []derived
	for _, line := range strings.Split(tmpl, "\n") {
		d, ok := derivedFor(line, lines)
		if !ok {
			continue
		}
		if !eof {
			fmt.Fprintf(out, "%s [%s] (%s): ", d.key, d.value, d.why)
			text, err := r.ReadString('\n')
			eof = err != nil
			if eof {
				fmt.Fprintln(out)
			}
			text = strings.TrimSpace(text)
			d.confirmed = !eof || text != ""
			if text != "" {
				d.value, d.why = text, "set at init"
			}
		}
		answers = append(answers, d)
	}
	return answers
}
