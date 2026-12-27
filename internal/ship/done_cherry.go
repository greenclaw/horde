package ship

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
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
			if err := fetchOriginBranch(repo.DoneTimeout, l.main, name); err != nil {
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
// shipped without a pull request ends. A task with a stop-check head that gets no record is told why. wrote is false
// only when the record was due and could not be written; blocked is branchHead's blockedError, when that is the reason.
func recordMerged(task, baseSHA, base, into string, w io.Writer) (wrote bool, blocked error) {
	none := func(err error) (bool, error) {
		fmt.Fprintf(w, "done: no record: %s\n", repo.CollapseSpace(err.Error()))
		if b := (blockedError{}); errors.As(err, &b) {
			return true, b
		}
		return true, nil
	}
	for _, name := range []string{"closed.json", "ship.json"} {
		if _, err := os.Lstat(filepath.Join(task, name)); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return none(err)
		}
	}
	sc, err := report.ReadStopCheck(task) // validates the head: it goes to git below
	if errors.Is(err, os.ErrNotExist) {   // an executor without Claude hooks writes none: its branch tip is the head
		// a Claude executor writes report.json at its start and no stop check until it claims: still working
		if ok, err := hooklessTask(task); err != nil {
			return none(err)
		} else if !ok {
			return none(errors.New("no stop check, and no agent-deck session names an executor tool other than claude: an unclaimed Claude task, or one whose session is gone"))
		}
		tip, err := branchHead(task, base, baseSHA, into)
		if err == nil && tip == "" {
			err = errors.New("no stop check and no task branch: nothing to prove the merge by")
		}
		if err != nil {
			return none(err)
		}
		sc = report.StopCheck{Head: tip}
	} else if errors.Is(err, report.ErrStopHead) {
		return none(err)
	} else if err != nil {
		return none(fmt.Errorf("stop-check.json: %w", err))
	}
	if sc.Head == "" {
		return true, nil
	}
	tip := "" // read before the proof, which holds for every task branch's tip then
	if common, err := repo.CommonDir(task); err == nil {
		l := leftover{main: filepath.Dir(common)}
		if branch, err := l.branchByTask(filepath.Base(task)); err == nil && branch != "" {
			tip, _ = l.branchTip(branch) // none: the record names the head alone
		}
	}
	proof, pr, err := proveMerged(task, sc, baseSHA, base, into)
	if err != nil {
		return none(err)
	}
	now := time.Now().Format(time.RFC3339)
	rec := ShipRecord{Command: "horde done", StartedAt: now, FinishedAt: now, LastLine: "DONE", OK: true, Head: sc.Head, Proof: proof, PR: pr.number, PRHead: pr.head}
	if pr.number == 0 && tip != sc.Head {
		rec.Tip = tip
	}
	shipPath := filepath.Join(task, "ship.json")
	writeFail := func(err error) (bool, error) {
		fmt.Fprintf(w, "done: record not written: %v\n", err)
		return false, nil
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return writeFail(err)
	}
	var f *os.File
	for i := 0; i < 100; i++ { // O_EXCL temp file, then os.Link so an existing ship.json is never overwritten
		name := filepath.Join(task, fmt.Sprintf(".horde-tmp-%d-%d", os.Getpid(), time.Now().UnixNano()))
		if f, err = os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); !errors.Is(err, os.ErrExist) { // one mode for ship.json, whoever writes it
			break
		}
	}
	if err != nil {
		return writeFail(err)
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return writeFail(err)
	}
	if err := f.Close(); err != nil {
		return writeFail(err)
	}
	// Re-check closed.json right before linking ship.json exclusively.
	if _, err := os.Lstat(filepath.Join(task, "closed.json")); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return none(err)
	}
	if err := os.Link(f.Name(), shipPath); errors.Is(err, os.ErrExist) {
		return true, nil
	} else if err != nil {
		return writeFail(err)
	}
	fmt.Fprintf(w, "done: recorded as merged into %s\n", proof)
	return true, nil
}

// blockedError: a branch other than Base keeps the task branch's work from being told from others': --into or the
// default branch cannot be read or holds the tip without a merge, or --into alone held the task's commits before. It
// says nothing about the task, so horde done stops before it removes anything.
type blockedError struct{ error }

func (e blockedError) Unwrap() error { return e.error }

// ErrNoOwnWork: the task branch holds no non-merge commit after the brief's Base that no branch of the merge proof
// already held before the merge that brought the task branch in, so its tip being there proves nothing about the task.
var ErrNoOwnWork = errors.New("the task branch holds no commit of its own after Base (empty, or fast-forwarded into the base)")

// BranchHead is the head horde done proves for a task without a stop check (an executor without Claude hooks): the tip
// of its local task branch, when that branch holds work of its own (else ErrNoOwnWork). "" and no error: no task branch.
func BranchHead(task string) (string, error) {
	brief, err := os.ReadFile(filepath.Join(task, "brief.md"))
	if err != nil {
		return "", err
	}
	_, sha := briefBaseLine(brief)
	base, _, err := shippedBase(task, brief)
	if err != nil {
		return "", err
	}
	return branchHead(task, base, sha, "")
}

// branchHead is BranchHead with every branch the merge proof may use: Base, --into and origin's default branch. A
// commit any of them held before the merge that brought the task branch into it is not the task's own; a branch that
// cannot be read proves nothing, so it is an error: a blockedError when that branch is not the Base.
func branchHead(task, base, baseSHA, into string) (string, error) {
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, task)
	if err != nil {
		return "", err
	}
	l := leftover{task: task, main: filepath.Dir(common)}
	branch, err := l.branchByTask(filepath.Base(task))
	if err != nil || branch == "" {
		return "", err
	}
	tip, err := l.branchTip(branch)
	if err != nil || tip == "" {
		return "", err
	}
	if baseSHA == "" {
		return "", errors.New("the brief's Base line names no commit")
	}
	start, err := repo.DoneRun(l.main, "git", "rev-parse", "--verify", baseSHA+"^{commit}")
	if err != nil {
		return "", err
	}
	origin, err := l.hasOrigin()
	if err != nil {
		return "", err
	}
	var def string
	if origin {
		if def, err = l.readDefaultBranch(); err == nil && def == "" {
			err = errors.New("origin names none")
		}
		if err != nil {
			return "", blockedError{fmt.Errorf("the default branch cannot be read, so no commit can be told to be the task's own: %w", err)}
		}
	}
	if base == "" {
		base = def
	}
	// what each branch that may prove the merge held before the task branch came in
	args := []string{"rev-list", "--no-merges", "-n", "1", tip, "^" + start}
	names := []string{base}
	for _, name := range []string{into, def} {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	const retry = "a run without --into may prove the merge by Base"
	extraInto := into != "" && into != base && into != def
	noInto := slices.Clone(args) // args without what --into alone excludes
	for _, name := range names {
		if !usableRef(name) {
			return "", fmt.Errorf("no usable base branch (%q)", name)
		}
		ref, err := l.fetchedTip(name, origin)
		if err != nil && name == into && extraInto {
			return "", blockedError{fmt.Errorf("--into %s cannot be read, so no commit can be told to be the task's own; %s: %w", into, retry, err)}
		}
		if err != nil {
			err = fmt.Errorf("%s cannot be read, so no commit can be told to be the task's own: %w", name, err)
			if name == def {
				err = blockedError{err}
			}
			return "", err
		}
		before := ref
		if in, err := l.isAncestor(tip, ref); err != nil {
			return "", err
		} else if in {
			m, err := l.mergedBy(start, tip, ref)
			if err != nil {
				return "", err
			}
			// ponytail: a tip on a branch's first-parent line (a fast-forward) has no merge to tell its work from the
			// branch's, so it is never taken, even when the lead fast-forwarded the task in, nor when another branch
			// brought it in with a merge: a branch fast-forwarded to the task's commit, and a task that only moved to
			// that branch's commit before the branch went on into the other one, are the same graph. A missing record
			// is the safe side: horde close ends the task, or a run without --into when that branch is the one
			switch {
			case m != tip:
			case name == base:
				return "", ErrNoOwnWork
			case name == into && extraInto:
				return "", blockedError{fmt.Errorf("%w: --into %s holds its tip without a merge; %s", ErrNoOwnWork, into, retry)}
			default:
				return "", blockedError{fmt.Errorf("%w: the default branch %s holds its tip without a merge; horde close ends the task", ErrNoOwnWork, name)}
			}
			before = m + "^1"
		}
		args = append(args, "^"+before)
		if name != into || !extraInto {
			noInto = append(noInto, "^"+before)
		}
	}
	work, err := repo.DoneRun(l.main, "git", args...)
	if err != nil {
		return "", err
	}
	if work == "" {
		if extraInto {
			if work, err = repo.DoneRun(l.main, "git", noInto...); err != nil {
				return "", err
			}
			if work != "" {
				return "", blockedError{fmt.Errorf("%w: --into %s held its commits; %s", ErrNoOwnWork, into, retry)}
			}
		}
		return "", ErrNoOwnWork
	}
	return tip, nil
}

// mergedBy is the oldest commit of ref's first-parent line after start that holds tip: the merge that brought it in,
// or tip itself (also when no such commit holds it). The commits holding tip are a prefix of the line, newest first.
func (l leftover) mergedBy(start, tip, ref string) (string, error) {
	out, err := repo.DoneRun(l.main, "git", "rev-list", "--first-parent", ref, "^"+start)
	if err != nil {
		return "", err
	}
	chain := strings.Fields(out)
	var ferr error
	i := sort.Search(len(chain), func(i int) bool {
		in, err := l.isAncestor(tip, chain[i])
		if err != nil {
			ferr = err
		}
		return !in
	})
	if ferr != nil {
		return "", ferr
	}
	if i == 0 {
		return tip, nil
	}
	return chain[i-1], nil
}

// isAncestor is merge-base --is-ancestor read as a verdict; an error is git failing.
func (l leftover) isAncestor(a, b string) (bool, error) {
	err := l.ancestor(a, b)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// TaskSession: an agent-deck session at path, titled title, is the task's: on its worktree tree (when there is one),
// or titled with its id at a path below the main checkout (the main checkout itself is the lead's, never an executor's).
func TaskSession(main, tree, id, title, path string) bool {
	if path == "" {
		return false
	}
	if tree != "" && repo.SamePath(path, tree) {
		return true
	}
	rel, err := filepath.Rel(repo.Canon(main), repo.RealPath(filepath.Dir(path))) // the directory may be gone too
	return title == id && err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// LaunchedAgy reports whether <taskDir>/launch.json is readable JSON naming harness "agy".
func LaunchedAgy(taskDir string) bool {
	data, err := os.ReadFile(filepath.Join(taskDir, "launch.json"))
	if err != nil {
		return false
	}
	var rec struct {
		Harness string `json:"harness"`
	}
	return json.Unmarshal(data, &rec) == nil && rec.Harness == "agy"
}

// hooklessTask: the task has agent-deck sessions (TaskSession) and every one names a tool other than claude, so its
// executor ran without Claude hooks and writes no stop check. A claude row (or a toolless row with a Claude session id)
// is false; a tool-naming row wins over launch.json; with no row or only rows naming no tool, LaunchedAgy decides.
func hooklessTask(task string) (bool, error) {
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, task)
	if err != nil {
		return false, err
	}
	main, id := filepath.Dir(common), filepath.Base(task)
	wts, err := deck.ListWorktrees(main)
	if err != nil {
		return false, err
	}
	tree := ""
	if wt, err := deck.WorktreeByTask(wts, id); err == nil {
		tree = wt.Path
	}
	var rows []struct {
		deck.DeckSession
		Tool string `json:"tool"`
	}
	if err := deck.ListAll(&rows); err != nil {
		return false, err
	}
	found, noTool := false, false
	for _, r := range rows {
		if !TaskSession(main, tree, id, r.Title, r.Path) {
			continue
		}
		if r.Tool == "claude" || (r.Tool == "" && r.Claude != "") {
			return false, nil
		}
		if r.Tool == "" {
			noTool = true
			continue
		}
		found = true
	}
	if found {
		return !noTool, nil
	}
	return LaunchedAgy(task), nil
}

// proveMerged names the ref that holds the task's work; the error says why there is no record. A stop-check head is
// taken as it is, without branchHead's test for own work: the graph cannot tell a head fast-forwarded into the base on
// purpose from one that only moved there, and such a head is in the base, so nothing is lost.
func proveMerged(task string, sc report.StopCheck, baseSHA, base, into string) (string, prMatch, error) {
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, task)
	if err != nil {
		return "", prMatch{}, err
	}
	l := leftover{task: task, main: filepath.Dir(common), head: sc.Head}
	if baseSHA == "" {
		return "", prMatch{}, errors.New("the brief's Base line names no commit")
	}
	start, err := repo.DoneRun(l.main, "git", "rev-parse", "--verify", baseSHA+"^{commit}")
	if err != nil {
		return "", prMatch{}, err
	}
	// a head at or outside Base is "merged" without the task having done anything
	noWork := errors.New("the stop check holds no commit of this task")
	if sc.Dirty || start == l.head {
		return "", prMatch{}, noWork
	}
	if err := l.ancestor(start, l.head); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 { // 1 is "not an ancestor"; anything else is git failing
			return "", prMatch{}, noWork
		}
		return "", prMatch{}, err
	}
	wts, err := deck.ListWorktrees(l.main)
	if err != nil {
		return "", prMatch{}, err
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
			return "", prMatch{}, fmt.Errorf("%s is the task's own branch", name)
		}
	}
	origin, err := l.hasOrigin()
	if err != nil {
		return "", prMatch{}, err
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
	proof, err := l.baseProof(own, base, origin, ignored)
	if err == nil || !origin { // the pull request proof runs only when the base cannot prove it, and only with an origin
		return proof, prMatch{}, err
	}
	m, perr := l.ownPRProof(own, base)
	if perr != nil {
		return "", prMatch{}, fmt.Errorf("%w; pull request: %w", err, perr)
	}
	return m.proof(), m, nil
}

// baseProof is proveMerged's proof by the base: the head and every task branch tip in it, by ancestry or patch.
func (l leftover) baseProof(own []string, base string, origin bool, ignored error) (string, error) {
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

// ownPRProof proves every existing task branch through a merged pull request of it, as deleteBranch would; with no
// task branch left, the stop check's head stands in for the tip under each of the task's branch names.
func (l leftover) ownPRProof(own []string, base string) (prMatch, error) {
	var m prMatch
	var errs []string
	found := false
	for _, b := range own {
		tip, err := l.branchTip(b)
		if err != nil {
			return prMatch{}, err
		}
		if tip == "" {
			continue
		}
		next, err := l.prProof(b, tip, base)
		if err != nil {
			return prMatch{}, err
		}
		// deleteBranch proves its branch by the recorded pull request: every task branch must be in that one
		if found && next.number != m.number {
			return prMatch{}, fmt.Errorf("the task's branches are in different pull requests (pr:#%d, pr:#%d)", m.number, next.number)
		}
		m, found = next, true
	}
	if found {
		return m, nil
	}
	for _, b := range own {
		m, err := l.prProof(b, l.head, base)
		if err == nil {
			return m, nil
		}
		errs = append(errs, err.Error())
	}
	return prMatch{}, errors.New(strings.Join(errs, "; "))
}

// fetchedTip is where branch points: origin's, fetched, when there is an origin, else the local one.
func (l leftover) fetchedTip(branch string, origin bool) (string, error) {
	ref := "refs/heads/" + branch
	if origin {
		ref = "refs/remotes/origin/" + branch
		if err := fetchOriginBranch(repo.DoneTimeout, l.main, branch); err != nil {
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

// verdict is repo.Contains's "not there", as opposed to a git command that failed.
type verdict = repo.NotIn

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

// contains proves commit is in ref: by ancestry, else by patch equivalence (repo.Contains).
func (l leftover) contains(ref, commit string) (patch bool, err error) {
	return repo.Contains(l.main, ref, commit)
}
