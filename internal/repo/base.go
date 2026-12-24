package repo

// The effective base of a stacked task: a brief whose Base line names the branch of another task keeps that branch
// after the other task shipped, was merged into the default branch and lost its branch on origin (2026-12-14: every
// task range of the gate fell back to the Base commit and read the default branch's merged files as the task's).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// NotIn is Contains's "not there", as opposed to a git command that failed.
type NotIn string

func (v NotIn) Error() string { return string(v) }

// commitRe is a commit id as a Base line writes it; anything else never goes to git.
var commitRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// fullCommitRe is a full object id of a SHA-1 or a SHA-256 repository (report.CommitIDRe).
var fullCommitRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Base is EffectiveBase's answer.
type Base struct {
	Name     string // the branch to read on origin: the brief's as written, or origin's default branch
	Note     string // the line to print once when Name is not the brief's branch, or a stacked task's base is unknown; else ""
	Gone     bool   // git ls-remote succeeded and origin has no such branch
	Unproven bool   // Name is the default branch, but the brief's Base commit is not proven in it: nothing ships unattended on it
	Err      error  // a git call that failed; Name is then the brief's branch
	NoBase   bool   // with Err: the task is stacked, or may be, so Name may be the wrong branch to ship into
}

// EffectiveBase is the branch horde reads on origin for a brief whose Base line is branch @ baseSHA: origin's default
// branch (git ls-remote --symref origin HEAD, then fetched) when branch, its origin/ prefix dropped as ship and done
// drop it, is gone from origin (git ls-remote --heads succeeds and lists no refs/heads/<branch>), as after a ship
// merged the stacked-on task and deleted its branch, whether or not that merge can be proven (a squash of several
// commits cannot, lead 2026-12-14; Unproven then holds the gate's ship for the lead, since a branch never pushed is gone
// too); else branch as written, so the caller's own fetch and warnings stay as they were (Err names a failed git call).
// The proof is ancestry or patch equivalence (Contains); a git failure inside it is named in the note. Each git call is
// bounded by DoneTimeout and stops with ctx.
//
// A task cut from another task's branch (FindParent) that has shipped with the Base commit in it reads that task's own
// effective base instead, also while origin still lists the other task's branch, and never the default branch when the
// other task went elsewhere. When that base is gone from origin too, the commit to prove is this brief's, which holds
// the other task's work, not the one the other task was cut from. A parent that cannot be read is Err, with a warning
// in Note, since the caller's own fetch of the branch says nothing about it.
func EffectiveBase(ctx context.Context, main, branch, baseSHA string) Base {
	return effectiveBase(ctx, main, branch, baseSHA, baseSHA, 0)
}

// maxStack bounds a chain of stacked tasks, so that briefs naming each other end.
const maxStack = 20

// effectiveBase is EffectiveBase for one level of the chain; prove is the Base commit of the task at its start.
func effectiveBase(ctx context.Context, main, branch, baseSHA, prove string, depth int) Base {
	b := Base{Name: branch}
	if !usableBranch(branch) {
		return b
	}
	git := gitIn(ctx, main)
	unknown := func(err error) Base {
		return Base{Name: branch, Err: err, NoBase: true, Note: fmt.Sprintf("warning: base: %s: the base of this stacked task is unknown (%s); using %s", branch, OneLine(err.Error(), 300), branch)}
	}
	switch p, err := FindParent(ctx, main, branch, baseSHA); {
	case err != nil && p.Stacked:
		return unknown(err)
	case err != nil: // a git call failed before that was known
		b.Err, b.NoBase = err, true
		return b
	case p.Holds && depth == maxStack:
		return unknown(fmt.Errorf("more than %d stacked tasks up from %s", maxStack, branch))
	case p.Holds:
		up := effectiveBase(ctx, main, p.Base, p.BaseSHA, prove, depth+1)
		switch {
		case up.Err != nil:
			return unknown(up.Err)
		case up.Gone: // its note says whether the merge is proven
			up.Note += fmt.Sprintf("; %s: task %s has shipped", branch, filepath.Base(p.Dir))
		case up.Name != strings.TrimPrefix(branch, "origin/"):
			up.Note = fmt.Sprintf("base: %s: this task was cut from task %s, which has shipped: using %s", branch, filepath.Base(p.Dir), up.Name)
		}
		return up
	}
	origin, err := hasOrigin(git)
	if err != nil {
		b.Err = err
		return b
	}
	if !origin {
		return b
	}
	name := strings.TrimPrefix(branch, "origin/")
	there, err := onOrigin(git, name)
	if err != nil { // a network error is not a deleted branch
		b.Err = err
		return b
	}
	if there {
		return b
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
	if commitRe.MatchString(prove) { // anything else never goes to git
		_, err = Contains(main, "refs/remotes/origin/"+def, prove)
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

type gitFunc func(args ...string) (string, error)

// gitIn runs git in main, each call bounded by DoneTimeout and ctx; an error names the call and git's first stderr line.
func gitIn(ctx context.Context, main string) gitFunc {
	return func(args ...string) (string, error) {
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
}

func hasOrigin(git gitFunc) (bool, error) {
	remotes, err := git("remote")
	return slices.Contains(strings.Fields(remotes), "origin"), err
}

// onOrigin: origin lists refs/heads/<name> now.
func onOrigin(git gitFunc, name string) (bool, error) {
	heads, err := git("ls-remote", "--heads", "origin", "refs/heads/"+name)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(heads, "\n") {
		if _, ref, _ := strings.Cut(line, "\t"); ref == "refs/heads/"+name {
			return true, nil
		}
	}
	return false, nil
}

// Parent is the task another task was cut from.
type Parent struct {
	Stacked       bool   // the Base branch is a task branch, or does not hold the Base commit
	Gone          bool   // origin (without one, the repository) was asked and has no such Base branch
	Dir           string // the parent's task directory, "" when none was found
	Base, BaseSHA string // the parent's own Base line, without origin/
	Head          string // the head it shipped, "" while it has not
	Holds         bool   // it shipped and the Base commit is in Head, or in the parent's base
}

var (
	taskBranchRe = regexp.MustCompile(`(?:^|/)task/([^/]+)$`)
	// report.BaseBranchRe and BaseRe in one: this package imports no other horde package
	baseLineRe = regexp.MustCompile(`Base:[ \t]*([^ \t\r\n@]*)[ \t]*@[ \t]*([0-9a-f]{7,40})\b`)
)

// IsTaskBranch: name ends in task/<ID>, whatever agent-deck's prefix.
func IsTaskBranch(name string) bool { return taskBranchRe.MatchString(name) }

// FindParent tells whether a task whose Base line is branch @ sha was cut from another task and finds that task.
// Stacked: branch is a task branch (task/<ID> under any prefix), or origin's copy of it (the local branch without an
// origin remote) does not hold sha, which is read from origin only when the local copy lacks it, so an ordinary task
// costs one ancestry check. The parent is the task of that ID, else a task whose branch or shipped head holds sha while
// its own Base commit does not (a sibling or the task itself holds it there): one that shipped before one still open,
// and one still open before a closed one. An unreadable brief, ship.json or git answer of the parent is an error.
func FindParent(ctx context.Context, main, branch, sha string) (p Parent, err error) {
	if !usableBranch(branch) || !commitRe.MatchString(sha) {
		return p, nil
	}
	git := gitIn(ctx, main)
	name := strings.TrimPrefix(branch, "origin/")
	m := taskBranchRe.FindStringSubmatch(name)
	if m == nil {
		in, gone, err := baseHolds(git, name, sha)
		if err != nil || in {
			var notIn NotIn
			p.Stacked = errors.As(err, &notIn)
			return p, err
		}
		p.Gone = gone
	}
	p.Stacked = true
	tasks := filepath.Join(main, ".horde", "tasks")
	if m != nil {
		if dir := filepath.Join(tasks, m[1]); m[1] != "." && m[1] != ".." {
			if _, err := os.Stat(dir); err == nil {
				p.Dir = dir
			} else if !errors.Is(err, os.ErrNotExist) {
				return p, err
			}
		}
	}
	if p.Dir == "" {
		if p.Dir, err = holder(git, tasks, sha); err != nil || p.Dir == "" {
			return p, err
		}
	}
	if p.Base, p.BaseSHA, err = briefBase(p.Dir); err != nil {
		return p, err
	}
	pr := 0
	if p.Head, pr, err = shippedHead(p.Dir); err != nil || p.Head == "" {
		return p, err
	}
	if err := haveCommit(git, p.Head, pr); err != nil {
		return p, fmt.Errorf("the head %.12s that task %s shipped is not in this repository (%w); the way out: merge %s into this task and set the brief's Base line to %s @ <its commit>",
			p.Head, filepath.Base(p.Dir), err, p.Base, p.Base)
	}
	if p.Holds, err = isIn(git, sha, p.Head); err == nil && !p.Holds {
		// a commit after the head on record (horde done, before it recorded the branch tip) that was merged with the rest
		p.Holds, _, err = baseHolds(git, p.Base, sha)
	}
	return p, err
}

// haveCommit: commit is here, after one fetch of pull request pr's head when it was not (pruned, or never fetched).
func haveCommit(git gitFunc, commit string, pr int) error {
	_, err := git("cat-file", "-e", commit+"^{commit}")
	if err == nil || pr == 0 {
		return err
	}
	if _, err := git("fetch", "-q", "origin", fmt.Sprintf("refs/pull/%d/head", pr)); err != nil {
		return err
	}
	_, err = git("cat-file", "-e", commit+"^{commit}")
	return err
}

// baseHolds: origin's copy of branch name holds sha, asked locally first; gone: origin has no such branch.
func baseHolds(git gitFunc, name, sha string) (in, gone bool, err error) {
	origin, err := hasOrigin(git)
	if err != nil {
		return false, false, err
	}
	if !origin {
		if refs, err := git("for-each-ref", "--format=%(refname)", "refs/heads/"+name); err != nil {
			return false, false, err
		} else if !slices.Contains(strings.Fields(refs), "refs/heads/"+name) {
			return false, true, nil
		}
		if err = isCommit(git, sha); err == nil {
			in, err = isIn(git, sha, "refs/heads/"+name)
		}
		return in, false, err
	}
	ref := "refs/remotes/origin/" + name
	if in, err := isIn(git, sha, ref); err == nil && in {
		return true, false, nil
	}
	there, err := onOrigin(git, name)
	if err != nil || !there {
		return false, err == nil, err
	}
	if _, err := git("fetch", "-q", "origin", "+refs/heads/"+name+":"+ref); err != nil {
		return false, false, err
	}
	if err := isCommit(git, sha); err != nil {
		return false, false, err
	}
	in, err = isIn(git, sha, ref)
	return in, false, err
}

// isCommit is a NotIn when sha names no commit here.
func isCommit(git gitFunc, sha string) error {
	if _, err := git("rev-parse", "--verify", "--quiet", sha+"^{commit}"); err != nil {
		return NotIn(fmt.Sprintf("the Base commit %s is not a commit here", sha))
	}
	return nil
}

// isIn: commit is ref or an ancestor of it; an error is a git call that gave no answer.
func isIn(git gitFunc, commit, ref string) (bool, error) {
	_, err := git("merge-base", "--is-ancestor", commit, ref)
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// holder is the directory of the task that brought sha in (FindParent), "" when there is none.
func holder(git gitFunc, tasks, sha string) (string, error) {
	full, err := git("rev-parse", "--verify", "--quiet", sha+"^{commit}")
	if err != nil {
		return "", nil // no commit here, so no branch here holds it
	}
	refs, err := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/remotes/origin")
	if err != nil {
		return "", err
	}
	heads := map[string][]string{} // task ID: its branches' tips and shipped head
	for _, line := range strings.Split(refs, "\n") {
		ref, tip, _ := strings.Cut(line, " ")
		if m := taskBranchRe.FindStringSubmatch(ref); m != nil {
			heads[m[1]] = append(heads[m[1]], tip)
		}
	}
	unread := map[string]error{} // task ID: why its ship.json names no head
	entries, err := os.ReadDir(tasks)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool { // a stray file is no task
		fi, err := os.Stat(filepath.Join(tasks, e.Name()))
		return err == nil && !fi.IsDir()
	})
	args := []string{"rev-list", "--ignore-missing", "--ancestry-path", "^" + full}
	for _, e := range entries {
		if head, _, err := shippedHead(filepath.Join(tasks, e.Name())); err != nil {
			unread[e.Name()] = err
		} else if head != "" {
			heads[e.Name()] = append(heads[e.Name()], head)
		}
		args = append(args, heads[e.Name()]...)
	}
	// one call for every task: the heads' commits that descend from sha; a head whose objects are gone is passed over
	out, err := git(args...)
	if err != nil {
		return "", err
	}
	holds := map[string]bool{full: true}
	for _, c := range strings.Fields(out) {
		holds[c] = true
	}
	best, rank := "", 0
	var hidden error // the first unread ship.json that may be the parent's, for want of a better one
	for _, e := range entries {
		found := slices.ContainsFunc(heads[e.Name()], func(h string) bool { return holds[h] })
		if !found && (unread[e.Name()] == nil || hidden != nil) {
			continue
		}
		dir := filepath.Join(tasks, e.Name())
		_, own, err := briefBase(dir)
		in := false
		if err == nil {
			in, err = isIn(git, full, own)
		}
		switch {
		case err == nil && in:
			continue // cut after sha: the task itself, a sibling or a later one
		case !found:
			hidden = unread[e.Name()]
			continue
		case err != nil:
			return "", err
		}
		r := 2
		if head, _, err := shippedHead(dir); err == nil && holds[head] {
			r = 3
		} else if FileExists(filepath.Join(dir, "closed.json")) {
			r = 1
		}
		if r > rank {
			best, rank = dir, r
		}
	}
	if best == "" {
		return "", hidden
	}
	return best, nil
}

// briefBase is the Base line of the brief of the task in dir, without origin/.
func briefBase(dir string) (branch, sha string, err error) {
	path := filepath.Join(dir, "brief.md")
	brief, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	header, _, _ := strings.Cut(string(brief), "\n## ")
	m := baseLineRe.FindStringSubmatch(header)
	if m == nil || !usableBranch(m[1]) {
		return "", "", fmt.Errorf("%s names no \"Base: <branch> @ <sha>\"", path)
	}
	return strings.TrimPrefix(m[1], "origin/"), m[2], nil
}

// shippedHead is the task's own commit its ship.json records (its tip in an integration pull request, else the pull
// request's head, else the head) and its pull request, "" for a task that has not shipped or was closed.
func shippedHead(dir string) (head string, pr int, err error) {
	if FileExists(filepath.Join(dir, "closed.json")) {
		return "", 0, nil
	}
	path := filepath.Join(dir, "ship.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	var rec struct {
		OK     bool   `json:"ok"`
		PR     int    `json:"pr"`
		Tip    string `json:"tip"`
		PRHead string `json:"pr_head"`
		Head   string `json:"head"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return "", 0, fmt.Errorf("%s: %w", path, err)
	}
	if !rec.OK {
		return "", 0, nil
	}
	head = cmp.Or(rec.Tip, rec.PRHead, rec.Head)
	if !fullCommitRe.MatchString(head) {
		return "", 0, fmt.Errorf("%s names no shipped head", path)
	}
	return head, rec.PR, nil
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
