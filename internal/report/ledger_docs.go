package report

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/repo"
)

// docsRule is what the profile says about files whose change does not void a check: the Post-accept paths
// globs, and the commands of the Docs check, which reads them and so gets no exemption.
type docsRule struct {
	globs    []string
	commands map[string]bool
}

// readDocsRule reads the main checkout's profile. A missing profile means no docs paths; any other read
// error is returned, and means no docs paths too.
func readDocsRule(taskDir, tree string) (docsRule, error) {
	main, ok := repo.MainCheckout(taskDir)
	if !ok {
		if _, found := repo.CheckoutAt(tree); !found {
			return docsRule{}, errors.New("main checkout not found; checks cannot be dated against the profile")
		}
		if main, ok = repo.MainCheckout(tree); !ok {
			return docsRule{}, nil // no .horde, so no profile
		}
	}
	data, err := os.ReadFile(filepath.Join(main, ".horde", "profile.md"))
	if errors.Is(err, fs.ErrNotExist) {
		return docsRule{}, nil
	} else if err != nil {
		return docsRule{}, fmt.Errorf("cannot read the profile, so no path counts as docs: %w", err)
	}
	r := docsRule{globs: repo.ParsePostAcceptPaths(data), commands: map[string]bool{}}
	line, _ := repo.ProfileLine(data, "Docs:")
	for _, s := range splitSegments(repo.ProfileValue(strings.TrimPrefix(line, "Docs:"))) {
		for _, c := range s.stages {
			if c != "cd" && !strings.HasPrefix(c, "cd ") { // set-up, not the docs check
				r.commands[c] = true
			}
		}
	}
	return r, nil
}

func (r docsRule) readsDocs(check string) bool {
	for _, s := range splitSegments(check) {
		for _, c := range s.stages {
			if r.commands[c] {
				return true
			}
		}
	}
	return false
}

// isDocs takes a path relative to the checked tree's root.
func isDocs(globs []string, rel string) bool {
	rel = filepath.ToSlash(filepath.Clean(rel))
	for _, g := range globs {
		if repo.MatchPostAcceptGlob(g, rel) {
			return true
		}
	}
	return false
}

// treeRel is p relative to the tree's root; an absolute path outside the tree stays absolute and so matches no
// glob. The last element is not resolved: a symlink counts by its own name.
func treeRel(top, p string) string {
	if !filepath.IsAbs(p) {
		return p
	}
	dir, err := evalPath(filepath.Dir(p))
	if err != nil {
		return p
	}
	full := filepath.Join(dir, filepath.Base(p))
	if rel, err := filepath.Rel(top, full); err == nil && isWithinDir(full, top) {
		return rel
	}
	return p
}

// codeGone returns a listed path outside the docs globs that no longer exists, or "". A deleted file has no
// time of its own and may have moved into the docs, so the exemption is then off.
func codeGone(top string, listed, changed, globs []string) string {
	var horde string // the main checkout's .horde, which a worktree names by an absolute path
	if main, ok := repo.MainCheckout(top); ok {
		horde, _ = evalPath(filepath.Join(main, ".horde"))
	}
	// gone: a path that is neither docs nor under .horde and is not on disk
	gone := func(f string) bool {
		expanded, ok := expandHomePath(f)
		if !ok {
			return true
		}
		rel := treeRel(top, expanded)
		if isDocs(globs, rel) || firstOutsideHorde(rel) == "" {
			return false
		}
		if filepath.IsAbs(rel) {
			if r, err := evalPath(rel); err == nil && horde != "" && isWithinDir(r, horde) {
				return false
			}
		} else {
			rel = filepath.Join(top, rel)
		}
		_, err := os.Lstat(rel)
		return err != nil
	}
	for _, f := range listed {
		if gone(f) {
			return f
		}
	}
	for _, f := range changed {
		first, _, _ := strings.Cut(strings.TrimSpace(f), " ") // "main.go (what changed)"
		if gone(first) && gone(f) {
			return first
		}
	}
	return ""
}

// newestPerCheck returns, for a check command, the change its passing run must be newer than and, for a docs
// file counted only because the exemption is off, the clause that says why. dir is the
// directory of the checked tree. A waived tree rule has no tree to make paths relative to, so no docs paths.
func newestPerCheck(taskDir, dir, tree string, changed []string, base string, waived bool) (func(string) (time.Time, string, string), []string) {
	var newest, code time.Time
	var newestName, codeName, gone string
	all := func(string) (time.Time, string, string) { return newest, newestName, "" }
	if waived {
		newest, newestName = newestChangedFiles(taskDir, dir, tree, changed)
		return all, nil
	}
	if tree == "" {
		return all, nil
	}
	var err error
	if newest, newestName, err = newestChange(dir, changed, base); err != nil {
		return all, []string{"freshness: " + err.Error()}
	}
	rule, err := readDocsRule(taskDir, tree)
	if err != nil {
		return all, []string{"freshness: " + err.Error()}
	}
	if len(rule.globs) == 0 {
		return all, nil
	}
	if code, codeName, gone, err = newestOutside(dir, changed, base, rule.globs); err != nil {
		return all, []string{"freshness: " + err.Error()}
	}
	return func(check string) (time.Time, string, string) {
		if rule.readsDocs(check) {
			return newest, newestName, ""
		}
		why := ""
		if gone != "" && isDocs(rule.globs, codeName) {
			why = " (docs exemption off: " + gone + " is gone)"
		}
		return code, codeName, why
	}, nil
}
