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

// trackedFiles lists the repository's tracked paths; nil when git cannot.
func trackedFiles(root string) []string {
	out, err := repo.GitOut("-c", "core.quotepath=off", "-C", root, "ls-files")
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// migrationDirs are the distinct directories named migrations or alembic on tracked paths, in path order.
func migrationDirs(tracked []string) []string {
	var dirs []string
	seen := map[string]bool{}
	for _, p := range tracked {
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

// shipScript is the ship command of a repository ship script, or "": .claude/scripts/ship-watch.sh, then
// scripts/ship/main.go, then the first executable regular file matching .claude/scripts/ship* or scripts/ship*;
// hasOrigin says whether the repository has an origin remote.
func shipScript(root string) (ship string, hasOrigin bool) {
	_, err := repo.GitOut("-C", root, "remote", "get-url", "origin")
	hasOrigin = err == nil
	switch {
	case repo.FileExists(filepath.Join(root, ".claude", "scripts", "ship-watch.sh")):
		return ".claude/scripts/ship-watch.sh {pr}", hasOrigin
	case repo.FileExists(filepath.Join(root, "scripts", "ship", "main.go")):
		return "make -s ship-bin && bin/horde-ship {pr}", hasOrigin
	}
	for _, pattern := range []string{".claude/scripts/ship*", "scripts/ship*"} {
		matches, _ := filepath.Glob(filepath.Join(root, pattern))
		sort.Strings(matches)
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
				rel, _ := filepath.Rel(root, m)
				return filepath.ToSlash(rel) + " {pr}", hasOrigin
			}
		}
	}
	return "", hasOrigin
}

// docsLike says whether a top-level entry goes to Open dirs; every other entry is code (fail closed).
func docsLike(name string) bool {
	switch name {
	case "docs", ".horde", ".planning", ".claude":
		return true
	}
	return strings.HasSuffix(name, ".md") || strings.HasPrefix(name, "LICENSE")
}

// topLevelSplit splits the tracked top-level entries into Code dirs and Open dirs; before the first commit it takes
// the entries on disk minus .git and what git ignores (node_modules, .venv). .horde is always open.
func topLevelSplit(root string) (code, open []string) {
	var names []string
	if out, err := repo.GitOut("-c", "core.quotepath=off", "-C", root, "ls-tree", "--name-only", "HEAD"); err == nil {
		if out != "" {
			names = strings.Split(out, "\n")
		}
	} else if out, err := repo.GitOut("-c", "core.quotepath=off", "-C", root, "ls-files", "-co", "--exclude-standard", "--directory"); err == nil {
		seen := map[string]bool{}
		for _, p := range strings.Split(out, "\n") {
			if n, _, _ := strings.Cut(p, "/"); n != "" && !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
		sort.Strings(names)
	}
	for _, n := range names {
		if docsLike(n) {
			open = append(open, n)
		} else {
			code = append(code, n)
		}
	}
	for _, n := range open {
		if n == ".horde" {
			return code, open
		}
	}
	return code, append(open, ".horde")
}

// reviewerStandard is the first of .claude/*guide*.md and CLAUDE.md in root, else none.
func reviewerStandard(root string) string {
	matches, _ := filepath.Glob(filepath.Join(root, ".claude", "*guide*.md"))
	sort.Strings(matches)
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() {
			return ".claude/" + filepath.Base(m)
		}
	}
	if repo.FileExists(filepath.Join(root, "CLAUDE.md")) {
		return "CLAUDE.md"
	}
	return "none"
}

// isTerminal says whether f is a character device (a terminal).
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// askProfile asks for each derived line in the template's order, showing the default and its reason: an empty answer
// keeps it, any text replaces it; at the end of in the remaining defaults are kept.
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
			if text = strings.TrimSpace(text); text != "" {
				d.value, d.why = text, "set at init"
			}
		}
		answers = append(answers, d)
	}
	return answers
}
