package ship

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"horde/internal/deck"
	"horde/internal/repo"
	"horde/internal/report"
)

// parseInto takes `--into <branch>` out of the arguments; given is true when the flag was typed (its value may be
// empty); ok is false for a flag without a value or given twice.
func parseInto(args []string) (into string, rest []string, given, ok bool) {
	for i := 0; i < len(args); i++ {
		if args[i] != "--into" {
			rest = append(rest, args[i])
			continue
		}
		if i+1 >= len(args) || given {
			return "", nil, false, false
		}
		into, given = args[i+1], true
		i++
	}
	return into, rest, given, true
}

// usableRef: a name goes to git as an argument and must not read as an option or a refspec.
func usableRef(n string) bool {
	return n != "" && !strings.HasPrefix(n, "-") && !strings.ContainsRune(n, ':')
}

// branchTip is the tip of the local branch of exactly this name ("" when there is none); for-each-ref alone would also
// match task/<id>/x for the pattern task/<id>.
func (l leftover) branchTip(name string) (string, error) {
	out, err := repo.DoneRun(l.main, "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/"+name)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if ref, tip, ok := strings.Cut(line, " "); ok && ref == "refs/heads/"+name {
			return tip, nil
		}
	}
	return "", nil
}

// taskBranches are the two names the task's branch can have (agent-deck's prefix depends on its config).
func taskBranches(id string) []string { return []string{"feature/task/" + id, "task/" + id} }

// branchByTask finds the task branch when git no longer lists its worktree (a retry after the tree was removed but the
// branch was kept). No such branch is not an error: an earlier run deleted it. Both names existing is.
func (l leftover) branchByTask(id string) (string, error) {
	var found []string
	for _, b := range taskBranches(id) {
		tip, err := l.branchTip(b)
		if err != nil {
			return "", err
		}
		if tip != "" {
			found = append(found, b)
		}
	}
	if len(found) > 1 {
		return "", fmt.Errorf("branches %s and %s both match task %s", found[0], found[1], id)
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return "", nil
}

// inBase proves a merge without a pull request, trying in order: the brief's base, the --into branch, origin's default
// branch; each by ancestry, else by patch equivalence. Without origin the local branches stand in. proof is "" when
// the base's ancestry proved it, else the line text naming how.
func (l leftover) inBase(base, tip string) (proof string, err error) {
	if l.head == "" {
		return "", errors.New("no pull request and no recorded head: the merge cannot be proven")
	}
	hasOrigin, err := l.hasOrigin()
	if err != nil {
		return "", err
	}
	if !usableRef(base) && !hasOrigin && !usableRef(l.into) {
		return "", fmt.Errorf("no usable base branch (%q)", base)
	}
	var errs []string
	baseLacksIt := false
	tried := map[string]bool{}
	try := func(name, label string) (string, bool) {
		if tried[name] {
			return "", false
		}
		tried[name] = true
		if !usableRef(name) {
			errs = append(errs, fmt.Sprintf("%s %q: no usable branch name", label, name))
			return "", false
		}
		ref, shown := "refs/heads/"+name, name
		if hasOrigin {
			ref, shown = "refs/remotes/origin/"+name, "origin/"+name
			if _, err := repo.DoneRun(l.main, "git", "fetch", "origin", name); err != nil {
				errs = append(errs, shown+": "+err.Error())
				return "", false
			}
		}
		patch, err := l.bothIn(ref, tip)
		if err != nil {
			var v verdict
			if label == "base" {
				baseLacksIt = errors.As(err, &v)
			}
			errs = append(errs, shown+": "+err.Error())
			return "", false
		}
		switch {
		case patch:
			return shown + " (patch equivalence)", true
		case label == "base":
			return "", true
		}
		return shown, true
	}
	if proof, ok := try(base, "base"); ok {
		return proof, nil
	}
	if l.into != "" {
		if proof, ok := try(l.into, "--into"); ok {
			return proof, nil
		}
	}
	if hasOrigin {
		if def := l.defaultBranch(); def != "" {
			if proof, ok := try(def, "default"); ok {
				return proof, nil
			}
		}
	}
	return "", proofError{strings.Join(errs, "; "), baseLacksIt}
}

func (l leftover) hasOrigin() (bool, error) {
	remotes, err := repo.DoneRun(l.main, "git", "remote")
	return slices.Contains(strings.Fields(remotes), "origin"), err
}

// recordMerged writes ship.json for a task whose work is proven merged and that has no terminal record, so that a task
// shipped without a pull request ends. A task with a stop-check head that gets no record is told why. false only when
// the record was due and could not be written.
func recordMerged(task, baseSHA, base, into string, w io.Writer) bool {
	none := func(err error) bool {
		fmt.Fprintf(w, "done: no record: %s\n", repo.CollapseSpace(err.Error()))
		return true
	}
	for _, name := range []string{"closed.json", "ship.json"} {
		if _, err := os.Lstat(filepath.Join(task, name)); err == nil {
			return true
		} else if !errors.Is(err, os.ErrNotExist) {
			return none(err)
		}
	}
	sc, err := report.ReadStopCheck(task) // validates the head: it goes to git below
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if errors.Is(err, report.ErrStopHead) {
		return none(err)
	}
	if err != nil {
		return none(fmt.Errorf("stop-check.json: %w", err))
	}
	if sc.Head == "" {
		return true
	}
	proof, err := proveMerged(task, sc, baseSHA, base, into)
	if err != nil {
		return none(err)
	}
	now := time.Now().Format(time.RFC3339)
	rec := ShipRecord{Command: "horde done", StartedAt: now, FinishedAt: now, LastLine: "DONE", OK: true, Head: sc.Head, Proof: proof}
	if err := repo.WriteJSONMode(filepath.Join(task, "ship.json"), rec, 0o600); err != nil { // one mode for ship.json, whoever writes it
		fmt.Fprintf(w, "done: record not written: %v\n", err)
		return false
	}
	fmt.Fprintf(w, "done: recorded as merged into %s\n", proof)
	return true
}

// proveMerged names the ref that holds the task's work; the error says why there is no record.
func proveMerged(task string, sc report.StopCheck, baseSHA, base, into string) (string, error) {
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, task)
	if err != nil {
		return "", err
	}
	l := leftover{task: task, main: filepath.Dir(common), head: sc.Head}
	if baseSHA == "" {
		return "", errors.New("the brief's Base line names no commit")
	}
	start, err := repo.DoneRun(l.main, "git", "rev-parse", "--verify", baseSHA+"^{commit}")
	if err != nil {
		return "", err
	}
	// a head at or outside Base is "merged" without the task having done anything
	noWork := errors.New("the stop check holds no commit of this task")
	if sc.Dirty || start == l.head {
		return "", noWork
	}
	if err := l.ancestor(start, l.head); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 { // 1 is "not an ancestor"; anything else is git failing
			return "", noWork
		}
		return "", err
	}
	wts, err := deck.ListWorktrees(l.main)
	if err != nil {
		return "", err
	}
	// the task's own branch holds its head by definition: it proves nothing
	own := taskBranches(filepath.Base(task))
	for _, wt := range wts {
		if wt.Branch != "" && repo.SamePath(wt.Path, sc.Tree) && !repo.SamePath(wt.Path, l.main) && !slices.Contains(own, wt.Branch) {
			own = append(own, wt.Branch)
		}
	}
	for _, name := range []string{base, into} {
		if slices.Contains(own, name) {
			return "", fmt.Errorf("%s is the task's own branch", name)
		}
	}
	origin, err := l.hasOrigin()
	if err != nil {
		return "", err
	}
	if base == "" {
		base = l.defaultBranch()
	}
	// with the worktree gone, a task branch under another name is only visible by where it points
	var ignored error
	if into != "" && into != base && into != l.defaultBranch() {
		// a ref that cannot be read is not used, and does not stop the Base from proving the merge
		switch at, err := l.fetchedTip(into, origin); {
		case err != nil:
			ignored = fmt.Errorf("--into %s: %w", into, err)
		case at == l.head:
			ignored = fmt.Errorf("--into %s is at the accepted head, so it proves nothing", into)
		default:
			l.into = into
		}
	}
	proof, err := l.inBase(base, l.head)
	if err != nil {
		var pe proofError
		if errors.As(err, &pe) && origin && pe.baseLacksIt {
			if _, local := l.contains("refs/heads/"+base, l.head); local == nil {
				return "", fmt.Errorf("the merge is not in origin/%s yet; push, then run horde done again", base)
			}
		}
		if ignored != nil {
			return "", fmt.Errorf("%w; %w", ignored, err)
		}
		return "", err
	}
	for _, b := range own {
		tip, err := l.branchTip(b)
		if err != nil {
			return "", err
		}
		if tip == "" || tip == l.head {
			continue
		}
		if proof, err = l.inBase(base, tip); err != nil {
			var pe proofError
			if errors.As(err, &pe) && pe.baseLacksIt {
				return "", fmt.Errorf("%s has commits after the accepted head", b)
			}
			return "", err
		}
	}
	if proof == "" { // the base's ancestry: the record names the ref all the same
		if proof = base; origin {
			proof = "origin/" + base
		}
	}
	return proof, nil
}

// fetchedTip is where branch points: origin's, fetched, when there is an origin, else the local one.
func (l leftover) fetchedTip(branch string, origin bool) (string, error) {
	ref := "refs/heads/" + branch
	if origin {
		ref = "refs/remotes/origin/" + branch
		if _, err := repo.DoneRun(l.main, "git", "fetch", "origin", branch); err != nil {
			return "", err
		}
	}
	return repo.DoneRun(l.main, "git", "rev-parse", "--verify", ref)
}

// proofError is inBase's refusal. baseLacksIt: the base (origin's, freshly fetched, when there is an origin) was judged
// not to hold the commits, as opposed to a fetch or git command that failed.
type proofError struct {
	msg         string
	baseLacksIt bool
}

func (e proofError) Error() string { return e.msg }

// verdict is cherried's "not there", as opposed to a git command that failed.
type verdict string

func (v verdict) Error() string { return string(v) }

// bothIn proves the stop-check head and the tip are in ref; patch is true when a cherry proof was needed.
func (l leftover) bothIn(ref, tip string) (patch bool, err error) {
	patch, err = l.contains(ref, tip)
	if err != nil {
		return false, err
	}
	// a head under the proven tip is covered; a rebased one (not under it) has to be in ref on its own
	if l.ancestor(l.head, tip) == nil {
		return patch, nil
	}
	p, err := l.contains(ref, l.head)
	return patch || p, err
}

// contains proves commit is in ref: by ancestry, else by patch equivalence.
func (l leftover) contains(ref, commit string) (patch bool, err error) {
	ancErr := l.ancestor(commit, ref)
	if ancErr == nil {
		return false, nil
	}
	if err := l.cherried(ref, commit); err != nil {
		return false, fmt.Errorf("%v; patch equivalence: %w", ancErr, err)
	}
	return true, nil
}

// cherried proves every commit of ref..commit has a patch-equivalent in ref. git cherry skips merge commits, so a
// range with one is never proven; an empty output is no proof either.
func (l leftover) cherried(ref, commit string) error {
	merges, err := repo.DoneRun(l.main, "git", "rev-list", "--merges", ref+".."+commit)
	if err != nil {
		return err
	}
	if merges != "" {
		return verdict("the branch has a merge commit")
	}
	out, err := repo.DoneRun(l.main, "git", "cherry", ref, commit)
	if err != nil {
		return err
	}
	if out == "" {
		return verdict("git cherry listed no commits")
	}
	missing := 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "-") {
			missing++
		}
	}
	if missing > 0 {
		return verdict(fmt.Sprintf("%d commit(s) are not in %s (+ in git cherry)", missing, ref))
	}
	// Patch ids do not see a pick that was reverted later (or a commit a later one undid): the files the branch changed
	// must read the same in ref. A later legitimate edit of one of them refuses wrongly, which keeps the branch.
	base, err := repo.DoneRun(l.main, "git", "merge-base", ref, commit)
	if err != nil {
		return err
	}
	names, err := repo.DoneRun(l.main, "git", "diff", "--no-renames", "--name-only", "-z", base, commit)
	if err != nil {
		return err
	}
	if files := strings.Split(strings.TrimRight(names, "\x00"), "\x00"); names != "" {
		_, err := repo.DoneRun(l.main, "git", append([]string{"--literal-pathspecs", "diff", "--quiet", ref, commit, "--"}, files...)...)
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return verdict("the files the branch changed differ in " + ref + " (a pick reverted or edited later?)")
		}
		if err != nil {
			return err
		}
	}
	return nil
}
