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
	// a backtick span that starts as a path is one path, spaces included
	scopeSpanRe = regexp.MustCompile("`((?:~/|/)[^`\n]*)`")
)

// writeScopePaths are the words of the Write line of the brief's "## Scope" section (up to the next "Name:" line, HTML
// comments left out) that look like a path, as written but for a trailing /** or /*: a word with a slash or a dot
// inside, or a backtick span starting with / or ~/. A bare word (lab), a URL, a <placeholder> and a one-part absolute
// word that does not exist (/handover) are not paths. A glob elsewhere in a path stays literal.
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
	add := func(p string) {
		if strings.HasSuffix(p, "/**") || strings.HasSuffix(p, "/*") {
			p = strings.TrimRight(p, "*")
		}
		if strings.ContainsAny(p, "<>") || strings.Contains(p, "://") || !strings.ContainsAny(p, "/.") || filepath.Clean(p) == "/" {
			return
		}
		if strings.HasPrefix(p, "/") && strings.Count(p, "/") == 1 {
			if _, err := os.Stat(p); err != nil {
				return
			}
		}
		paths = append(paths, p)
	}
	rest := scopeSpanRe.ReplaceAllStringFunc(write.String(), func(span string) string {
		add(strings.Trim(span, "`"))
		return " "
	})
	for _, w := range strings.FieldsFunc(rest, func(r rune) bool { return strings.ContainsRune(" \t\r\n,;", r) }) {
		add(strings.TrimRight(strings.TrimLeft(w, "([{'\"`"), ")]}'\"`:."))
	}
	return paths
}

// scopePath is a path of a task's Write line: as written, and absolute and clean (relative ones under the main checkout).
type scopePath struct{ text, abs string }

// reportWriteOverlap prints one line per path of this brief's Write line that another unfinished task's Write line
// also covers (the same path, or a directory above or below it) outside the tasks' worktrees, where a worktree does
// not separate them: an absolute or ~/ path, or a relative one git ignores in the main checkout. A path in a task's
// own worktree or its own .horde/tasks directory never counts. A warning only, and so is a failure: an unreadable
// brief skips that task (a directory without one is no task), a failed git skips the relative paths.
func reportWriteOverlap(prefix, main, taskDir string, brief []byte, out io.Writer) {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "~" // still compares ~/ paths with each other
	}
	var query []string           // for one git check-ignore, over every task's relative paths
	asked := map[string]string{} // absolute path -> its query
	resolve := func(id string, brief []byte) []scopePath {
		var ps []scopePath
		for _, text := range writeScopePaths(brief) {
			p := scopePath{text, filepath.Clean(text)}
			rel, inHome := strings.CutPrefix(text, "~/")
			switch {
			case inHome:
				p.abs = filepath.Join(home, rel)
			case !filepath.IsAbs(text):
				if !filepath.IsLocal(text) || p.abs == "." {
					continue
				}
				rel = p.abs
				p.abs = filepath.Join(main, rel)
			}
			if ownPath(main, id, p.abs) {
				continue
			}
			if !inHome && !filepath.IsAbs(text) && asked[p.abs] == "" {
				asked[p.abs] = ignoreQuery(main, rel)
				query = append(query, asked[p.abs])
			}
			ps = append(ps, p)
		}
		return ps
	}
	own := resolve(filepath.Base(taskDir), brief)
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
	shared := func(p scopePath) bool { // absolute as written, or ignored
		return filepath.IsAbs(p.text) || strings.HasPrefix(p.text, "~/") || slices.Contains(ignored, asked[p.abs])
	}
	said := map[string]bool{} // a path named twice is one line
	for _, p := range own {
		if !shared(p) || said[p.abs] {
			continue
		}
		said[p.abs] = true
		for _, e := range entries {
			if slices.ContainsFunc(others[e.Name()], func(o scopePath) bool {
				return shared(o) && (within(p.abs, o.abs) || within(o.abs, p.abs))
			}) {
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

// ignoreQuery is the form of a relative path git check-ignore gets: cut at the first symlink (git fails the whole call
// on a path beyond one), and with a slash unless it exists as a file, so a dir/ pattern matches an absent directory.
func ignoreQuery(main, rel string) string {
	parts := strings.Split(rel, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		fi, err := os.Lstat(filepath.Join(main, p))
		if err != nil {
			break
		}
		if fi.Mode()&os.ModeSymlink != 0 || i == len(parts)-1 && !fi.IsDir() {
			return p
		}
	}
	return rel + "/"
}
