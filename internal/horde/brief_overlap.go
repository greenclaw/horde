package horde

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/ship"
)

var (
	scopeFieldRe   = regexp.MustCompile(`^[A-Z][A-Za-z -]*:`)
	briefCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)
	// a backtick span with the path parts attached to it: `internal/x`/launch.go is one path, `lab/x`(new) is lab/x
	scopeSpanRe = regexp.MustCompile("((?:[^\\s,;`(){}]*/)?)`([^`\n]*)`((?:/[^\\s,;`(){}]*)?)")
)

// writeScopePaths are the paths of the Write line of the brief's "## Scope" section (up to the next "Name:" line, HTML
// comments left out): the words with a slash or a dot inside, and the backtick spans starting with / or ~/, which may
// hold spaces. A bare word (lab), a URL, a <placeholder> and a one-part absolute word not written as a directory
// (/handover) are not paths.
func writeScopePaths(brief []byte) []string {
	var write strings.Builder
	scope, in := false, false
	for _, line := range strings.Split(briefCommentRe.ReplaceAllString(string(brief), " "), "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			scope, in = strings.HasPrefix(h, "Scope"), false
			continue
		}
		if scopeFieldRe.MatchString(line) {
			line, in = strings.CutPrefix(line, "Write:")
		}
		if scope && in {
			write.WriteString(line + "\n")
		}
	}
	var paths []string
	add := func(text, seps string) {
		for _, w := range scopeWords(text, seps) {
			if p := scopeWordPath(w); p != "" {
				paths = append(paths, p)
			}
		}
	}
	text, at := write.String(), 0
	for _, m := range scopeSpanRe.FindAllStringSubmatchIndex(text, -1) {
		add(text[at:m[0]], " \t\r\n,;")
		span, seps := text[m[2]:m[3]]+text[m[4]:m[5]]+text[m[6]:m[7]], " \t\r\n,;"
		if strings.HasPrefix(span, "/") || strings.HasPrefix(span, "~/") {
			seps = ",;"
		}
		add(span, seps)
		at = m[1]
	}
	add(text[at:], " \t\r\n,;")
	return paths
}

// scopeWords splits text at seps; a comma inside braces, as in lab/{a,b}, splits nothing.
func scopeWords(text, seps string) []string {
	depth := 0
	return strings.FieldsFunc(text, func(r rune) bool {
		switch {
		case r == '{':
			depth++
		case r == '}':
			depth = max(depth-1, 0)
		case strings.ContainsRune(" \t\r\n", r) && strings.ContainsRune(seps, r):
			depth = 0 // a brace left open ends with its word
		}
		return strings.ContainsRune(seps, r) && depth == 0
	})
}

// scopeWordPath is the path a word of the Write line names, or "" (writeScopePaths has the rules).
func scopeWordPath(w string) string {
	p := strings.TrimRight(strings.TrimLeft(strings.TrimSpace(w), "([{'\"`"), ")]}'\"`:.")
	if strings.HasSuffix(p, "/**") || strings.HasSuffix(p, "/*") {
		p = strings.TrimRight(p, "*")
	}
	switch {
	case strings.ContainsAny(p, "<>"), strings.Contains(p, "://"), !strings.ContainsAny(p, "/."), filepath.Clean(p) == "/",
		strings.HasPrefix(p, "/") && strings.Count(p, "/") == 1:
		return ""
	}
	return p
}

// scopePath is a path of a task's Write line: as written, and absolute and clean (relative ones under the main checkout).
// One with a glob or braces is the directory above the first component that holds them, unless the checkout or the home
// directory lies in it: that would cover everything, so such a path stays literal.
type scopePath struct {
	text, abs string
	asks      []string // the git check-ignore queries of a relative path; a glob is asked about as written too
	glob      bool
}

// reportWriteOverlap prints one line per path of this brief's Write line that another unfinished task's Write line
// also covers (the same path, or a directory above or below it) outside the tasks' worktrees, where a worktree does
// not separate them: an absolute or ~/ path, or a relative one git ignores in the main checkout (of two relative paths
// the deeper one decides). A path in a task's own worktree or its own .horde/tasks directory never counts; tree is this
// task's worktree when the caller knows it, else "". A warning only, and so is a failure: an unreadable brief skips
// that task (a directory without one is no task), a failed git skips the relative paths.
func reportWriteOverlap(prefix, main, taskDir, tree string, brief []byte, out io.Writer) {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "~" // still compares ~/ paths with each other
	}
	var query []string // for one git check-ignore, over every task's relative paths
	abs := func(text string) string {
		if rel, ok := strings.CutPrefix(text, "~/"); ok {
			return filepath.Join(home, rel)
		}
		if filepath.IsAbs(text) {
			return filepath.Clean(text)
		}
		return filepath.Join(main, text)
	}
	relative := func(text string) bool { return !filepath.IsAbs(text) && !strings.HasPrefix(text, "~/") }
	resolve := func(id string, brief []byte) []scopePath {
		var ps []scopePath
		for _, text := range writeScopePaths(brief) {
			p := scopePath{text: text, abs: abs(text)}
			if relative(text) {
				if !filepath.IsLocal(text) || p.abs == main {
					continue
				}
				p.asks = ignoreQueries(main, filepath.Clean(text))
			}
			if i := strings.IndexAny(text, "*?[{"); i >= 0 {
				dir := text[:strings.LastIndex(text[:i], "/")+1]
				if d := abs(dir); dir != "" && !within(main, d) && !within(home, d) {
					p.text, p.abs, p.glob = dir, d, true
					if relative(text) {
						p.asks = append(p.asks, ignoreQueries(main, filepath.Clean(dir))...)
					}
				}
			}
			if ownPath(main, id, p.abs) {
				continue
			}
			query = append(query, p.asks...)
			ps = append(ps, p)
		}
		return ps
	}
	own := resolve(filepath.Base(taskDir), brief)
	if tree != "" {
		own = slices.DeleteFunc(own, func(p scopePath) bool { return within(p.abs, tree) })
	}
	if len(own) == 0 {
		return
	}
	tasksDir := filepath.Join(main, ".horde", "tasks")
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		fmt.Fprintf(out, "%s: warning: Write scope not compared with other tasks: %v\n", prefix, err)
		return
	}
	others := map[string][]scopePath{}
	for _, e := range entries {
		dir := filepath.Join(tasksDir, e.Name())
		if fi, err := os.Stat(dir); err == nil && !fi.IsDir() || repo.SamePath(dir, taskDir) {
			continue
		}
		if _, _, _, finished := ship.TaskState(dir); finished {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, "brief.md"))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(out, "%s: warning: Write scope of task %s not compared: %v\n", prefix, e.Name(), err)
			}
			continue
		}
		others[e.Name()] = resolve(e.Name(), text)
	}
	ignored, err := gitIgnored(main, query)
	if err != nil {
		fmt.Fprintf(out, "%s: warning: relative Write paths not compared with other tasks: %s\n", prefix, repo.OneLine(err.Error(), 300))
	}
	shared := func(p scopePath) bool {
		return !relative(p.text) || slices.ContainsFunc(p.asks, func(q string) bool { return slices.Contains(ignored, q) })
	}
	overlap := func(a, b scopePath) bool {
		if within(b.abs, a.abs) {
			a, b = b, a // a is the deeper one
		} else if !within(a.abs, b.abs) {
			return false
		}
		if !relative(a.text) || !relative(b.text) {
			return shared(a) && shared(b)
		}
		if a.abs == b.abs && a.glob != b.glob { // logs/ holds what logs/*.log writes
			return shared(a) || shared(b)
		}
		return shared(a) && (a.abs != b.abs || shared(b))
	}
	said := map[string]bool{} // a path named twice is one line
	for _, p := range own {
		for _, e := range entries {
			key := p.abs + "\x00" + e.Name()
			if !said[key] && slices.ContainsFunc(others[e.Name()], func(o scopePath) bool { return overlap(p, o) }) {
				said[key] = true
				fmt.Fprintf(out, "%s: warning: %s is also in the Write scope of running task %s: both write it outside their worktrees\n", prefix, p.text, e.Name())
			}
		}
	}
}

// within reports whether the clean path p is dir or lies under it, by whole components.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// ownPath reports whether the clean path p is in the task's own directory or its own worktree, which agent-deck names
// after the branch (<prefix>task/<ID>, slashes as dashes).
func ownPath(main, id, p string) bool {
	if within(p, filepath.Join(main, ".horde", "tasks", id)) {
		return true
	}
	rest, ok := strings.CutPrefix(p, filepath.Join(main, ".worktrees")+"/")
	tree, _, _ := strings.Cut(rest, "/")
	return ok && (tree == "task-"+id || strings.HasSuffix(tree, "-task-"+id))
}

// ignoreQueries are the forms of a relative path git check-ignore gets. The path is cut at the first symlink or
// directory with its own .git, since git fails the whole call on a path beyond a symlink or in a submodule. One that is
// not a file gets a slash, so a dir/ pattern matches an absent directory, and is asked about a second time with a
// made-up child: git calls a directory that holds a tracked file not ignored, though new files in it are. The
// child has an extension, so an allowlist that ignores names without one (*, !*/, !*.*) does not ignore it.
// ponytail: an allowlist by extension (*, !*/, !*.go) still ignores the child: one warning too many
// ponytail: a submodule never checked out has no .git and still fails the call (one warning); read .gitmodules if it matters
func ignoreQueries(main, rel string) []string {
	parts := strings.Split(rel, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		fi, err := os.Lstat(filepath.Join(main, p))
		if err != nil {
			break
		}
		if fi.Mode()&os.ModeSymlink != 0 || i == len(parts)-1 && !fi.IsDir() {
			return []string{p}
		}
		if _, err := os.Lstat(filepath.Join(main, p, ".git")); err == nil {
			return []string{p}
		}
	}
	return []string{rel + "/", rel + "/horde-probe.x"}
}

// linkedWorktree is the root of the linked git worktree dir lies in, "" for a main checkout or no repository.
func linkedWorktree(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if main, ok := repo.CheckoutAt(d); ok {
			if main == d {
				return ""
			}
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}
