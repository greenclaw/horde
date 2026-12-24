package repo

// Regenerable: the profile's one generated file and the command that rebuilds it. A base conflict limited to it is
// resolved by horde gate (a merge commit in the executor's tree, the base side, then the command); horde ship and the
// gate's own later checks read such a head by the rule of MergedBase.

import (
	"errors"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Regenerable is the profile's "Regenerable: <path> -> <command>"; the zero value is off.
type Regenerable struct{ Path, Command string }

// ParseRegenerable reads the profile's Regenerable line: the zero value when the key is missing, none or TODO, an
// error naming what is wrong with any other value, so a typo is never silently off.
func ParseRegenerable(profile []byte) (Regenerable, error) {
	line, ok := ProfileLine(profile, "Regenerable")
	if !ok {
		return Regenerable{}, nil
	}
	_, v, _ := strings.Cut(line, ":")
	if v = ProfileValue(v); v == "" {
		return Regenerable{}, nil
	}
	p, c, ok := strings.Cut(v, " -> ")
	p, c = Unquote(strings.TrimSpace(p)), strings.TrimSpace(c)
	if strings.HasPrefix(c, "`") { // markup; other quotes are sh's: "./my gen" is one program, and the owner's window shows them
		c = Unquote(c)
	}
	switch {
	case !ok:
		return Regenerable{}, fmt.Errorf("%q has no \" -> \"; write Regenerable: <repo-relative path> -> <command>", v)
	case strings.HasPrefix(p, "/"):
		return Regenerable{}, fmt.Errorf("%q is an absolute path; name the file relative to the repository root", p)
	case slices.Contains(strings.Split(p, "/"), ".."):
		return Regenerable{}, fmt.Errorf("%q holds \"..\"; name the file relative to the repository root", p)
	case strings.ContainsAny(p, "*?[\\"):
		return Regenerable{}, fmt.Errorf("%q is a glob; name one file", p)
	case p == "" || path.Clean(p) == ".":
		return Regenerable{}, fmt.Errorf("%q names no path; write Regenerable: <repo-relative path> -> <command>", v)
	case c == "":
		return Regenerable{}, fmt.Errorf("%q has no command after \" -> \"", v)
	}
	return Regenerable{Path: path.Clean(p), Command: c}, nil
}

// SafeGit holds for every git process horde starts in a tree an executor can write (its hooks, its config): no hook,
// fsmonitor, pager or signing program of the repository's may run.
var SafeGit = [][2]string{{"core.hooksPath", "/dev/null"}, {"core.fsmonitor", "false"}, {"core.pager", "cat"}, {"commit.gpgSign", "false"}}

// GitConfigEnv is env with kv added as GIT_CONFIG_COUNT entries, which git reads like -c, for one exec.Cmd: the
// entries env already holds keep their numbers, the new ones follow.
func GitConfigEnv(env []string, kv [][2]string) ([]string, error) {
	n := 0
	out := make([]string, 0, len(env)+2*len(kv)+1)
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "GIT_CONFIG_COUNT="); ok {
			var err error
			if n, err = strconv.Atoi(v); err != nil || n < 0 {
				return nil, fmt.Errorf("GIT_CONFIG_COUNT is %q, not a count", v)
			}
			continue
		}
		out = append(out, e)
	}
	for i, p := range kv {
		out = append(out, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n+i, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n+i, p[1]))
	}
	return append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(n+len(kv))), nil
}

// ErrNeedsResolution: the merge conflicts beyond the Regenerable path, so only the executor may resolve it.
var ErrNeedsResolution = errors.New("needed conflict resolution")

// MergeTree merges a and b in memory in the repository at dir (git merge-tree --write-tree): the result tree, conflict
// markers included, and the conflicted paths, none for a clean merge.
func MergeTree(dir, a, b string) (tree string, conflicts []string, err error) {
	out, err := exec.Command("git", "-C", dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", a, b).Output()
	ee := (*exec.ExitError)(nil)
	switch {
	case errors.As(err, &ee) && ee.ExitCode() == 1: // a conflict: the tree, then the conflicted paths
	case errors.As(err, &ee) && len(strings.TrimSpace(string(ee.Stderr))) > 0:
		return "", nil, fmt.Errorf("git merge-tree failed (%s)", strings.TrimSpace(string(ee.Stderr)))
	case err != nil:
		return "", nil, fmt.Errorf("git merge-tree failed (%v)", err)
	}
	parts := strings.Split(string(out), "\x00")
	for _, p := range parts[1:] {
		if p != "" && !slices.Contains(conflicts, p) {
			conflicts = append(conflicts, p)
		}
	}
	if tree = parts[0]; tree == "" || err != nil && len(conflicts) == 0 {
		return "", nil, fmt.Errorf("git merge-tree %.7s %.7s printed no tree or no conflicted path", a, b)
	}
	return tree, conflicts, nil
}

// HandMerges are the merges among revs (git log arguments), oldest first, that are not what git itself makes of their
// parents: a conflict somebody resolved, or a clean merge changed by hand. An error, beside the merges git could compare,
// names each it could not: a failed merge-tree (git before 2.38 has no --write-tree) or a merge of more than two
// parents, which git show --remerge-diff (git 2.35) cannot compare either.
func HandMerges(dir string, revs ...string) ([]string, error) {
	out, err := GitOut(append([]string{"-C", dir, "log", "--merges", "--reverse", "--format=%H %T %P"}, revs...)...)
	if err != nil || out == "" {
		return nil, err
	}
	var hand []string
	var errs []error
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line) // the commit, its tree, the parents
		if len(f) != 4 {
			errs = append(errs, fmt.Errorf("the merge %.7s has %d parents", f[0], len(f)-2))
			continue
		}
		tree, conflicts, err := MergeTree(dir, f[2], f[3])
		if err != nil {
			errs = append(errs, fmt.Errorf("the merge %.7s: %w", f[0], err))
		} else if len(conflicts) > 0 || tree != f[1] {
			hand = append(hand, f[0])
		}
	}
	return hand, errors.Join(errs...)
}

// MergedBase is the rule horde ship and horde gate read a head against after a merge of the base commit b into from:
// the tree the diff to that head starts from and the paths it may touch. A clean merge gives its tree and globs (the
// Post-accept paths); a conflict only in regen (the Regenerable path, "" when off), which the gate regenerated, gives
// the merge-tree result, conflict markers included, and globs plus regen; any other conflict is ErrNeedsResolution.
func MergedBase(dir, from, b, regen string, globs []string) (tree string, allowed []string, regenerated bool, err error) {
	tree, conflicts, err := MergeTree(dir, from, b)
	switch {
	case err != nil:
		return "", nil, false, err
	case len(conflicts) == 0:
		return tree, globs, false, nil
	case regen == "" || !slices.Equal(conflicts, []string{regen}):
		return "", nil, false, ErrNeedsResolution
	}
	return tree, append(slices.Clone(globs), regen), true, nil
}

// RegenMerged says why to is not a head the gate's regeneration made from from (nil when it is): from is on to's
// first-parent line, a merge is on that line whose second parent baseRef (refs/remotes/origin/<base>) contains, and the
// diff from MergedBase of from and that parent to to touches only regen and globs. It is the rule the gate's tree checks
// hold a regen.json against; horde ship holds the same parent to origin's Base itself.
func RegenMerged(dir, from, to, baseRef, regen string, globs []string) error {
	if regen == "" {
		return errors.New("the profile names no Regenerable path")
	}
	line, err := GitOut("-C", dir, "rev-list", "--first-parent", from+".."+to)
	if err != nil {
		return err
	}
	walk := strings.Fields(line)
	if len(walk) == 0 {
		return fmt.Errorf("%.7s has no commit after %.7s", to, from)
	}
	if p, err := GitOut("-C", dir, "rev-parse", "--verify", "--quiet", walk[len(walk)-1]+"^1^{commit}"); err != nil || p != from {
		return fmt.Errorf("%.7s is not on the first-parent line of %.7s", from, to)
	}
	merges, err := GitOut("-C", dir, "rev-list", "--first-parent", "--merges", from+".."+to)
	if err != nil {
		return err
	}
	m := strings.Fields(merges)
	if len(m) == 0 {
		return fmt.Errorf("no merge between %.7s and %.7s", from, to)
	}
	b, err := GitOut("-C", dir, "rev-parse", "--verify", "--quiet", m[0]+"^2^{commit}")
	if err != nil {
		return err
	}
	// a merge of anything but the base would bring unreviewed commits past the gate's tree checks
	if exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", b, baseRef).Run() != nil {
		return fmt.Errorf("the merge %.7s brought in %.7s, which %s does not contain", m[0], b, strings.TrimPrefix(baseRef, "refs/remotes/"))
	}
	tree, allowed, _, err := MergedBase(dir, from, b, regen, globs)
	if err != nil {
		return fmt.Errorf("the merge of %.7s into %.7s %w", b, from, err)
	}
	out, err := exec.Command("git", "-C", dir, "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=none", tree, to).Output()
	if err != nil {
		return fmt.Errorf("git diff %.7s %.7s failed (%v)", tree, to, err)
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	if f := PostAcceptOutside(files, allowed); f != "" {
		return fmt.Errorf("%s changed beyond the merge of %.7s", f, b)
	}
	return nil
}

// RepoDriver names the first filter or merge driver the repository's own config (local or worktree scope, includes
// counted) defines: git status and add run filters and merge-tree runs merge drivers, chosen by .gitattributes, and a
// sandbox can write both; a driver of the user's global config (git-lfs) is out of its reach. "" when there is none. horde commit and the gate's
// regeneration refuse to run git in a tree whose repository defines one.
func RepoDriver(tree string) (string, error) {
	cmd := exec.Command("git", "-C", tree, "config", "--show-scope", "--get-regexp", `^(filter\.|merge\..*\.driver$)`)
	out, err := cmd.Output()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 1 {
		return "", nil // no such key
	} else if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		scope, rest, _ := strings.Cut(line, "\t")
		if scope == "local" || scope == "worktree" {
			key, _, _ := strings.Cut(rest, " ")
			return key, nil
		}
	}
	return "", nil
}
