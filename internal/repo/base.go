package repo

// The effective base of a stacked task: a brief whose Base line names the branch of another task keeps that branch
// after the other task shipped, was merged into the default branch and lost its branch on origin (2026-12-14: every
// task range of the gate fell back to the Base commit and read the default branch's merged files as the task's).

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

// NotIn is Contains's "not there", as opposed to a git command that failed.
type NotIn string

func (v NotIn) Error() string { return string(v) }

// commitRe is a commit id as a Base line writes it; anything else never goes to git.
var commitRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// Base is EffectiveBase's answer.
type Base struct {
	Name     string // the branch to read on origin: the brief's as written, or origin's default branch
	Note     string // the line to print once when Name is the default branch, else ""
	Gone     bool   // git ls-remote succeeded and origin has no such branch
	Unproven bool   // Name is the default branch, but the Base commit is not proven in it: nothing ships unattended on it
	Err      error  // a git call that failed; Name is then the brief's branch
}

// EffectiveBase is the branch horde reads on origin for a brief whose Base line is branch @ baseSHA: origin's default
// branch (git ls-remote --symref origin HEAD, then fetched) when branch, its origin/ prefix dropped as ship and done
// drop it, is gone from origin (git ls-remote --heads succeeds and lists no refs/heads/<branch>), as after a ship
// merged the stacked-on task and deleted its branch, whether or not that merge can be proven (a squash of several
// commits cannot, lead 2026-12-14; Unproven then holds the gate's ship for the lead, since a branch never pushed is gone
// too); else branch as written, so the caller's own fetch and warnings stay as they were (Err names a failed git call).
// The proof is ancestry or patch equivalence (Contains); a git failure inside it is named in the note. Each git call is
// bounded by DoneTimeout and stops with ctx.
func EffectiveBase(ctx context.Context, main, branch, baseSHA string) Base {
	b := Base{Name: branch}
	if !usableBranch(branch) {
		return b
	}
	git := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, DoneTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", main}, args...)...).Output()
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(ee.Stderr) > 0 {
			line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
			err = fmt.Errorf("%w: %s", err, line)
		}
		if err != nil {
			err = fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return strings.TrimRight(string(out), "\n"), err
	}
	remotes, err := git("remote")
	if err != nil {
		b.Err = err
		return b
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return b
	}
	name := strings.TrimPrefix(branch, "origin/")
	heads, err := git("ls-remote", "--heads", "origin", "refs/heads/"+name)
	if err != nil { // a network error is not a deleted branch
		b.Err = err
		return b
	}
	for _, line := range strings.Split(heads, "\n") {
		if _, ref, _ := strings.Cut(line, "\t"); ref == "refs/heads/"+name {
			return b
		}
	}
	b.Gone = true
	sym, err := git("ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		b.Err = err
		return b
	}
	def := ""
	for _, line := range strings.Split(sym, "\n") {
		if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
			def, _, _ = strings.Cut(ref, "\t")
			break
		}
	}
	if !usableBranch(def) || def == name {
		b.Err = fmt.Errorf("origin names no usable default branch (%q)", def)
		return b
	}
	// an explicit refspec: a single-branch clone or a custom fetch refspec would leave origin/<default> stale
	if _, err := git("fetch", "-q", "origin", "+refs/heads/"+def+":refs/remotes/origin/"+def); err != nil {
		b.Err = err
		return b
	}
	b.Name, b.Unproven = def, true
	var notIn NotIn
	err = NotIn("no Base commit")
	if commitRe.MatchString(baseSHA) { // anything else never goes to git
		_, err = Contains(main, "refs/remotes/origin/"+def, baseSHA)
	}
	switch {
	case errors.As(err, &notIn):
		b.Note = fmt.Sprintf("base: %s is gone from origin; merge into %s not proven (a squash?): using %s", branch, def, def)
	case err != nil:
		b.Note = fmt.Sprintf("base: %s is gone from origin; merge into %s not checked (%s): using %s", branch, def, OneLine(err.Error(), 200), def)
	default: // proven
		b.Note, b.Unproven = fmt.Sprintf("base: %s is gone from origin and merged into %s: using %s", branch, def, def), false
	}
	return b
}

// usableBranch: a name goes to git as an argument and must not read as an option or a refspec.
func usableBranch(n string) bool {
	return n != "" && !strings.HasPrefix(n, "-") && !strings.ContainsRune(n, ':')
}

// Contains proves commit is in ref in dir: by ancestry, else by patch equivalence (patch true). A NotIn in the error
// is the verdict "not there", anything else a git command that failed.
func Contains(dir, ref, commit string) (patch bool, err error) {
	if _, ancErr := DoneRun(dir, "git", "merge-base", "--is-ancestor", commit, ref); ancErr != nil {
		if err := cherried(dir, ref, commit); err != nil {
			return false, fmt.Errorf("%s is not proven to be in %s: %v; patch equivalence: %w", commit, ref, ancErr, err)
		}
		return true, nil
	}
	return false, nil
}

// cherried proves every commit of ref..commit has a patch-equivalent in ref. git cherry skips merge commits, so a
// range with one is never proven; an empty output is no proof either. A squash of several commits has a patch id of
// its own, so it proves none of them.
func cherried(dir, ref, commit string) error {
	merges, err := DoneRun(dir, "git", "rev-list", "--merges", ref+".."+commit)
	if err != nil {
		return err
	}
	if merges != "" {
		return NotIn("the branch has a merge commit")
	}
	out, err := DoneRun(dir, "git", "cherry", ref, commit)
	if err != nil {
		return err
	}
	if out == "" {
		return NotIn("git cherry listed no commits")
	}
	missing := 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "-") {
			missing++
		}
	}
	if missing > 0 {
		return NotIn(fmt.Sprintf("%d commit(s) are not in %s (+ in git cherry)", missing, ref))
	}
	// Patch ids do not see a pick that was reverted later (or a commit a later one undid): the files the branch changed
	// must read the same in ref. A later legitimate edit of one of them refuses wrongly, which keeps the branch.
	base, err := DoneRun(dir, "git", "merge-base", ref, commit)
	if err != nil {
		return err
	}
	names, err := DoneRun(dir, "git", "diff", "--no-renames", "--name-only", "-z", base, commit)
	if err != nil {
		return err
	}
	if files := strings.Split(strings.TrimRight(names, "\x00"), "\x00"); names != "" {
		_, err := DoneRun(dir, "git", append([]string{"--literal-pathspecs", "diff", "--quiet", ref, commit, "--"}, files...)...)
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return NotIn("the files the branch changed differ in " + ref + " (a pick reverted or edited later?)")
		}
		if err != nil {
			return err
		}
	}
	return nil
}
