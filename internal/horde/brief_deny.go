package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// denyRule is a deny rule that closes paths to the Edit and Write tools: the directory it is anchored at and the
// components of its pattern below it, none for everything under dir. below: only what lies under a match is closed.
type denyRule struct {
	dir   string
	parts []string
	below bool
}

// parseDenyRule reads an Edit(...) or Read(...) rule (a Read rule blocks Edit and Write too) as Claude Code anchors it:
// // at the root, ~/ at home, anything else at the session's tree. ok is false for every other form: another tool, a bare
// tool name, a ! rule, a [!...] class, .. in the path, ** before the end, a last component of stars with a slash behind it.
// ponytail: a pattern without a slash (.env, *.pem) closes that name at any depth, here only at the top of the tree: a
// missed warning, never a wrong one
func parseDenyRule(rule, tree, home string) (r denyRule, ok bool) {
	rule, isEdit := strings.CutPrefix(rule, "Edit(")
	if !isEdit {
		if rule, ok = strings.CutPrefix(rule, "Read("); !ok {
			return r, false
		}
	}
	pat, ok := strings.CutSuffix(rule, ")")
	if !ok || strings.HasPrefix(pat, "!") || strings.Contains(pat, "[!") { // path.Match negates a class only with ^
		return r, false
	}
	r.dir = tree
	if rest, found := strings.CutPrefix(pat, "//"); found {
		r.dir, pat = "/", rest
	} else if rest, found := strings.CutPrefix(pat, "~/"); found {
		r.dir, pat = home, rest
	}
	if strings.Trim(pat, "/.") == "" || slices.Contains(strings.Split(pat, "/"), "..") {
		return r, false
	}
	r.below = strings.HasSuffix(pat, "/")
	pat = path.Clean("/" + pat)
	if r.below && strings.Trim(path.Base(pat), "*") == "" { // docs/*/ leaves the files right under docs open
		return r, false
	}
	pat, star := strings.CutSuffix(pat, "/*")
	r.below = r.below || star
	for strings.HasSuffix(pat, "/**") {
		pat, r.below = strings.TrimSuffix(pat, "/**"), true
	}
	if pat != "" {
		r.parts = strings.Split(pat[1:], "/")
	}
	return r, !slices.Contains(r.parts, "**")
}

// covers reports whether the rule closes the whole of a Write path: abs is clean, isDir a path known to be a directory. A
// component of the Write path that holds a glob or braces is covered only by the same text or by *.
func (r denyRule) covers(abs string, isDir bool) bool {
	if !within(abs, r.dir) {
		return false
	}
	if len(r.parts) == 0 {
		return true
	}
	parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(abs, r.dir), "/"), "/")
	if len(parts) < len(r.parts) {
		return false
	}
	for i, p := range r.parts {
		w := parts[i]
		if p == w || p == "*" && w != "**" {
			continue
		}
		if ok, err := path.Match(p, w); !ok || err != nil || strings.ContainsAny(w, "*?[]{}") {
			return false
		}
	}
	return len(parts) > len(r.parts) || !r.below || isDir // docs/** closes the directory docs, not a file of that name
}

// reportDenied prints one line naming every Write path of the brief that a deny rule of the project closes as a whole,
// with the rule (t:#343). It reads .claude/settings.json at Base, the copy the executor's worktree gets, and
// .claude/settings.local.json of the main checkout, the one Claude Code uses in a worktree; user and managed settings are
// not read. tree is the executor's worktree, where relative paths and rules are anchored. A rule parseDenyRule does not
// know is skipped, and so is a relative rule with a ! rule after it in the same file, which may reopen the path (one in
// the other file cannot: a carve-out reaches only rules of its own source). A Write path without a slash at the end is a
// directory only when the main checkout or the disk has one there. It never
// refuses: a missing file is silent, one it cannot read or parse is a warning line.
func reportDenied(prefix, main, tree, base string, brief []byte, out io.Writer) {
	write := writeScopePaths(brief)
	if len(write) == 0 {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "~" // still compares ~/ paths with ~/ rules
	}
	const shared, local = ".claude/settings.json", ".claude/settings.local.json"
	var said, closed []string
	check := func(file string, data []byte, err error) {
		var s struct {
			Permissions struct {
				Deny []any `json:"deny"`
			} `json:"permissions"`
		}
		if err == nil && data != nil {
			err = json.Unmarshal(data, &s)
		}
		if err != nil {
			fmt.Fprintf(out, "%s: warning: Write paths not compared with the deny rules of %s: %v\n", prefix, file, err)
			return
		}
		var deny []string // an entry that is no string is one more unknown form
		for _, d := range s.Permissions.Deny {
			if text, ok := d.(string); ok {
				deny = append(deny, text)
			}
		}
		for i, text := range deny {
			r, ok := parseDenyRule(text, tree, home)
			relative := ok && !strings.HasPrefix(text[len("Edit("):], "/") && !strings.HasPrefix(text[len("Edit("):], "~/")
			if !ok || relative && slices.ContainsFunc(deny[i+1:], func(d string) bool { return strings.Contains(d, "(!") }) {
				continue
			}
			for _, w := range write {
				abs, onDisk := filepath.Join(tree, w), filepath.Join(main, w) // a queued launch has no worktree yet
				if rel, ok := strings.CutPrefix(w, "~/"); ok {
					abs = filepath.Join(home, rel)
					onDisk = abs
				} else if filepath.IsAbs(w) {
					abs = filepath.Clean(w)
					onDisk = abs
				}
				fi, err := os.Stat(onDisk)
				if !slices.Contains(said, w) && r.covers(abs, strings.HasSuffix(w, "/") || err == nil && fi.IsDir()) {
					said, closed = append(said, w), append(closed, fmt.Sprintf("%s (%s in %s)", w, text, file))
				}
			}
		}
	}
	data, err := settingsAtBase(main, base, shared)
	check(shared, data, err)
	data, err = os.ReadFile(filepath.Join(main, local))
	if errors.Is(err, os.ErrNotExist) {
		data, err = nil, nil
	}
	check(local, data, err)
	if len(closed) > 0 {
		fmt.Fprintf(out, "%s: warning: Write paths a project deny rule closes: %s\n", prefix, strings.Join(closed, ", "))
	}
}

// settingsAtBase is the file in the Base commit's tree, nil when the tree has none.
func settingsAtBase(main, base, file string) ([]byte, error) {
	if base == "" {
		return nil, errors.New("brief has no Base commit")
	}
	git, err := baseGit(main)
	if err != nil {
		return nil, err
	}
	if found, err := git("ls-tree", "--name-only", "--full-tree", base, "--", file); err != nil || found == "" {
		return nil, err
	}
	text, err := git("show", base+":"+file)
	return []byte(text), err
}
