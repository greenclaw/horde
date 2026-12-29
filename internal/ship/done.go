package ship

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

func RunDone(args []string, stdout, stderr io.Writer) int {
	into, args, given, ok := parseInto(args)
	given0 := into
	into = strings.TrimPrefix(into, "origin/") // an origin/ name means the same branch, as in the brief's Base
	if !ok || len(args) != 1 {
		fmt.Fprintln(stderr, "usage: horde done [--into <branch>] <task dir>")
		return 64
	}
	if given && !usableRef(into) {
		fmt.Fprintf(stderr, "horde: --into %q is not a usable branch name\n", given0)
		return 1
	}
	dir, err := report.ResolveTask(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "horde:", err)
		return 1
	}
	last, proven, ok := cleanupRun(dir, into, false, stdout)
	if ok {
		releaseHint(dir, stdout)
	}
	taskOpenRecords(dir, proven, stdout, stderr) // here, not in cleanupRun: horde watch runs that unread
	fmt.Fprintln(stdout, last)
	if !ok {
		return 1
	}
	return 0
}

// releaseHint names horde remind --on-release after a ship or done of a task whose Base is not origin's default
// branch, since such work reaches production only with a later release. Any failure prints nothing.
func releaseHint(task string, w io.Writer) {
	brief, err := os.ReadFile(filepath.Join(task, "brief.md"))
	if err != nil {
		return
	}
	base, _, berr := shippedBase(task, brief)
	common, err := repo.CommonDir(task)
	if base == "" || err != nil || berr != nil {
		return
	}
	main := filepath.Dir(common)
	sym, err := repo.DoneRun(main, "git", "ls-remote", "--symref", "origin", "HEAD") // short: horde done's last line waits for it
	if err != nil {
		return
	}
	for _, line := range strings.Split(sym, "\n") {
		if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
			if def, _, _ := strings.Cut(ref, "\t"); def != "" && def != base {
				fmt.Fprintf(w, "hint: a check that needs the next release: horde remind --on-release %s --task %s <text>\n", repo.ShellWord(main), repo.ShellWord(task))
			}
			return
		}
	}
}

// leftover is what a session-mode task left behind, once every precondition for removing it holds.
type leftover struct {
	task, main, tree string
	branch           string // "" when the worktree was already gone and git no longer lists it
	head             string // the commit the stop check recorded
	session          deck.DeckSession
	into             string // horde done --into: a branch the work reached, tried after the brief's base
	proven           bool   // the merge is proven, or the branch is already gone and ship.json says ok
}

// cleanup removes a finished session-mode task's agent-deck session and worktree, and its branch when the merge is
// proven. It removes nothing unless every precondition holds. It prints one line per action and ends with "done: ok"
// or "done: left <what>"; true means nothing was left.
func cleanup(task string, w io.Writer) bool {
	last, _, ok := cleanupRun(task, "", false, w)
	fmt.Fprintln(w, last)
	return ok
}

// CleanupIfMerged is horde done for a caller that must never clean up an unproven task (horde watch): done's merge
// proof and record, then its cleanup only when ship.json exists after them. recorded: ship.json exists; clean: the
// cleanup ended "done: ok". Lines as horde done prints them go to w. It names no open records: nobody reads them.
func CleanupIfMerged(task string, w io.Writer) (recorded, clean bool) {
	last, recorded, clean := cleanupRun(task, "", true, w)
	if last != "" {
		fmt.Fprintln(w, last)
	}
	return recorded, clean
}

// cleanupRun is the run behind cleanup, CleanupIfMerged and horde done, with the branch the work reached (horde done
// --into) as one more proof for the merge. It returns its last line unprinted, always one line, so that the caller can
// print more before it; "" when onlyMerged stopped an unproven task.
func cleanupRun(task, into string, onlyMerged bool, w io.Writer) (last string, recorded, clean bool) {
	say := func(format string, a ...any) { fmt.Fprintf(w, "cleanup: "+format+"\n", a...) }
	refuse := func(err error) (string, bool, bool) {
		if onlyMerged && !recorded { // the line horde watch reports and starts its unproven clock by
			fmt.Fprintf(w, "done: no record: %s\n", repo.CollapseSpace(err.Error()))
		}
		return "done: left everything: " + repo.CollapseSpace(err.Error()), recorded, false
	}
	brief, err := os.ReadFile(filepath.Join(task, "brief.md"))
	if err != nil {
		return refuse(err)
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return "done: subagent task, nothing to clean", false, true
	}
	_, baseSHA := briefBaseLine(brief)
	base, _, err := shippedBase(task, brief) // a stacked task went where its shipped parent did
	if err != nil {                          // where is unknown: the parent's branch must not prove the merge
		return refuse(fmt.Errorf("the task this one was cut from cannot be read: %w", err))
	}
	// before findLeftover: the record says "merged", whatever the cleanup can still remove
	wrote, blocked := recordMerged(task, baseSHA, base, into, w)
	if onlyMerged {
		if _, err := os.Lstat(filepath.Join(task, "ship.json")); err != nil {
			return "", false, false
		}
		recorded = true
	}
	if !wrote {
		return refuse(errors.New("ship.json could not be written; nothing was removed"))
	}
	l, err := findLeftover(task, say)
	if err != nil {
		return refuse(err)
	}
	if into != "" && slices.Contains(append(taskBranches(filepath.Base(task)), l.branch), into) {
		return refuse(fmt.Errorf("--into %s is the task's own branch", into))
	}
	// the session names the executor's tool, which a run that can read or leave out that branch needs for the record
	if blocked != nil {
		return refuse(blocked)
	}
	if l.head == "" { // no stop check: the head done recorded from the task branch, if any (recordMerged)
		l.head = recordedHead(task)
	}
	l.into = into
	// no branch listed, or its ref gone: nothing left to prove the merge on, so an ok record stands
	if tip, err := l.branchTip(l.branch); err == nil && tip == "" {
		l.proven = shippedOK(task)
	}
	left := l.remove(base, say)
	recorded = recorded || l.proven
	if len(left) > 0 {
		return "done: left " + strings.Join(left, ", "), recorded, false
	}
	return "done: ok", recorded, true
}

// briefBaseLine is the brief header's Base branch (without origin/) and Base commit; either may be "".
func briefBaseLine(brief []byte) (base, sha string) {
	header, _, _ := strings.Cut(string(brief), "\n## ")
	if m := report.BaseBranchRe.FindStringSubmatch(header); m != nil {
		base = strings.TrimPrefix(m[1], "origin/")
	}
	if m := report.BaseRe.FindStringSubmatch(header); m != nil {
		sha = m[1]
	}
	return base, sha
}

// shippedOK reports whether the task's ship.json records a successful ship.
func shippedOK(task string) bool {
	var rec ShipRecord
	data, err := os.ReadFile(filepath.Join(task, "ship.json"))
	return err == nil && json.Unmarshal(data, &rec) == nil && rec.OK
}

// recordedHead is the head of the task's ship.json when it is a commit id, else "".
func recordedHead(task string) string {
	var rec ShipRecord
	if data, err := os.ReadFile(filepath.Join(task, "ship.json")); err != nil || json.Unmarshal(data, &rec) != nil || !report.CommitIDRe.MatchString(rec.Head) {
		return ""
	}
	return rec.Head
}

// findLeftover identifies the executor's tree and session and refuses whatever it cannot prove safe to remove.
func findLeftover(task string, say func(string, ...any)) (leftover, error) {
	l := leftover{task: task}
	id := filepath.Base(task)
	sc, err := report.ReadStopCheck(task)
	byBranch := errors.Is(err, os.ErrNotExist)
	var pathErr *os.PathError
	switch {
	case byBranch:
	case errors.As(err, &pathErr):
		return l, fmt.Errorf("the executor's tree is unknown: %w", err)
	case err != nil && !errors.Is(err, report.ErrStopHead), !filepath.IsAbs(sc.Tree): // a bad head is no recorded head
		return l, errors.New("stop-check.json names no executor tree")
	default:
		l.tree, l.head = sc.Tree, sc.Head
	}
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, task)
	if err != nil {
		return l, err
	}
	l.main = filepath.Dir(common)
	wts, err := deck.ListWorktrees(l.main)
	if err != nil {
		return l, err
	}
	gone := false
	if l.tree == "" {
		wt, err := deck.WorktreeByTask(wts, id)
		switch {
		case errors.Is(err, deck.ErrNoWorktree):
			if l.tree, err = l.goneTree(wts, id, err); err != nil {
				return l, err
			}
			gone, byBranch = true, false // from here as a recorded tree that is gone: a session needs the task's title
		case err != nil:
			return l, err
		default:
			l.tree, l.branch = wt.Path, wt.Branch
		}
	}
	treeDesc := fmt.Sprintf("the recorded tree %s", l.tree)
	if byBranch {
		treeDesc = fmt.Sprintf("the tree on branch %s", l.branch)
	}
	if repo.SamePath(l.tree, l.main) {
		return l, fmt.Errorf("%s is the main checkout", treeDesc)
	}
	if own, err := repo.DoneRun(".", "git", "rev-parse", "--show-toplevel"); err == nil && repo.SamePath(own, l.tree) {
		return l, fmt.Errorf("%s is the caller's working tree", treeDesc)
	}
	listed := false
	for _, wt := range wts {
		// a gone tree git still lists was switched to a branch that is not the task's: branchByTask names the task's
		if !gone && repo.SamePath(wt.Path, l.tree) {
			listed = true
			l.branch = wt.Branch
			break
		}
	}
	switch _, err := os.Stat(l.tree); {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return l, err
	case !listed:
		return l, fmt.Errorf("%s is not a worktree of %s", l.tree, l.main)
	case l.branch == "":
		return l, fmt.Errorf("%s has a detached HEAD: its commits could be lost", l.tree)
	}
	if l.branch == "" {
		if l.branch, err = l.branchByTask(id); err != nil {
			return l, err
		}
	}
	if err := l.checkClean(say); err != nil {
		return l, err
	}
	l.session, err = deck.ExecutorSession(l.tree, sc.Session, id, byBranch, treeDesc)
	if err == nil {
		err = deck.TreeInUse(l.tree, l.session.ID)
	}
	if err == nil && gone && l.branch == "" && !shippedOK(task) {
		// never launched, or launched on a branch of another name; after a ship it is a second run
		_, serr := os.Lstat(filepath.Join(task, "closed.json"))
		if serr == nil && l.session.ID != "" { // horde close ended the task: its session goes
			return l, nil
		}
		err = fmt.Errorf("no worktree of task %s and no branch %s was found", id, strings.Join(taskBranches(id), " or "))
		if serr != nil {
			err = fmt.Errorf("%w; horde close ends a task that did not ship", err)
		}
	}
	return l, err
}

// goneTree is the path of the executor's tree when no stop check names it, git lists no worktree on the task's branch
// (noTree is that error) and the tree is proven gone from disk: the path of the task's one agent-deck row, else the
// directory agent-deck makes for the branch. A tree that is detached, mid-rebase or on another branch looks the same in
// git's list, so any worktree that could be it refuses.
func (l leftover) goneTree(wts []deck.WorktreeEntry, id string, noTree error) (string, error) {
	for _, wt := range wts {
		if repo.SamePath(wt.Path, l.main) {
			continue
		}
		if wt.Branch == "" {
			return "", fmt.Errorf("%w; worktree %s is detached (or in a rebase) and may be the task's", noTree, wt.Path)
		}
		// a branch under an agent-deck prefix (me/feature/task/<ID>) is the task's too, which WorktreeByTask does not find
		if dir := filepath.Base(wt.Path); dir == "feature-task-"+id || dir == "task-"+id || strings.HasSuffix(wt.Branch, "/task/"+id) {
			return "", fmt.Errorf("%w; worktree %s is on branch %s", noTree, wt.Path, wt.Branch)
		}
	}
	var all []deck.DeckSession
	if err := deck.ListAll(&all); err != nil {
		return "", err
	}
	all = slices.DeleteFunc(all, func(s deck.DeckSession) bool { return !TaskSession(l.main, "", id, s.Title, s.Path) })
	if len(all) > 1 {
		return "", fmt.Errorf("%w; agent-deck sessions %s and %s both match the task", noTree, all[0].ID, all[1].ID)
	}
	tree := filepath.Join(l.main, ".worktrees", "feature-task-"+id)
	if len(all) == 1 {
		tree = all[0].Path
	}
	switch _, err := os.Lstat(tree); {
	case err == nil:
		return "", fmt.Errorf("%w; %s exists", noTree, tree)
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%w; %w", noTree, err)
	}
	return tree, nil
}

// checkClean refuses a tree with anything uncommitted, untracked files included whatever the git config hides.
func (l leftover) checkClean(say func(string, ...any)) error {
	if _, err := os.Stat(l.tree); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	out, err := repo.DoneRun(l.tree, "git", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	if out == "" {
		return nil
	}
	for _, line := range strings.Split(out, "\n") {
		say("uncommitted: %s", line)
	}
	return fmt.Errorf("%s has uncommitted changes", l.tree)
}

// remove deletes the session, the worktree and the proven branch, in that order, and returns what is left.
func (l *leftover) remove(base string, say func(string, ...any)) []string {
	all := func(err error) []string {
		say("%v", err)
		var left []string
		if l.session.ID != "" {
			left = append(left, "session "+l.session.ID)
		}
		left = append(left, "worktree "+l.tree)
		if l.branch != "" {
			left = append(left, "branch "+l.branch)
		}
		return left
	}
	if id := l.session.ID; id == "" {
		say("no agent-deck session uses %s", l.tree)
		session, err := deck.TmuxPaneInTree(l.tree)
		switch {
		case deck.NoTmux(err):
			say("tmux check unavailable: %v; treating it as no panes", err)
		case err != nil:
			return all(fmt.Errorf("tmux check failed: %w; cannot prove no session uses %s", err, l.tree))
		}
		if session != "" {
			return all(fmt.Errorf("tmux session %s still has a pane in %s; agent-deck has no row for it (it may have been dropped by another agent-deck TUI); stop it, then run horde done again", session, l.tree))
		}
	} else {
		// A failed stop is not final: a stopped or never-started session is "not running". Without --force, remove
		// below refuses a session whose process is alive, and only then does the failed stop matter.
		stopErr := l.session.Run(l.main, "session", "stop", id)
		if stopErr == nil {
			say("stopped agent-deck session %s", id)
		}
		if err := l.checkClean(say); err != nil { // it may have written until it stopped
			return all(err)
		}
		if err := l.session.Run(l.main, "remove", id); err != nil {
			if stopErr != nil {
				say("%v", stopErr)
			}
			return all(err)
		}
		say("removed agent-deck session %s", id)
		l.session = deck.DeckSession{}
	}
	if _, err := os.Stat(l.tree); err == nil {
		if _, err := repo.DoneRun(l.main, "git", "worktree", "remove", l.tree); err != nil {
			return all(err)
		}
		say("removed worktree %s", l.tree)
	} else {
		say("worktree %s is gone", l.tree)
	}
	var left []string
	if _, err := repo.DoneRun(l.main, "git", "worktree", "prune"); err != nil {
		say("%v", err)
		left = append(left, "worktree prune")
	}
	if l.branch == "" {
		say("no branch feature/task/%s or task/%s exists: already gone, none deleted", filepath.Base(l.task), filepath.Base(l.task))
		return left
	}
	if err := l.deleteBranch(base, say); err != nil {
		say("kept branch %s: %v", l.branch, err)
		left = append(left, "branch "+l.branch)
	}
	return left
}

// deleteBranch deletes the task branch when the merge is proven and no commit of the branch is outside what was merged.
func (l *leftover) deleteBranch(base string, say func(string, ...any)) error {
	tip, err := l.branchTip(l.branch)
	if err != nil {
		return err
	}
	if tip == "" {
		say("branch %s is already gone", l.branch)
		return nil
	}
	if _, err := os.Stat(filepath.Join(l.task, "closed.json")); err == nil {
		return errors.New("the task was closed, not shipped")
	}
	if base == "" {
		base = l.defaultBranch()
	}
	if l.branch == base {
		return errors.New("it is the base branch")
	}
	var ship ShipRecord
	var proof string // how the merge was proven when the base's ancestry did not (done_cherry.go)
	if data, err := os.ReadFile(filepath.Join(l.task, "ship.json")); err == nil {
		_ = json.Unmarshal(data, &ship) // unreadable: no pull request, the base has to prove the merge
	}
	var prErr error
	if ship.PR > 0 {
		err = l.mergedPR(ship, tip)
		if err == nil && l.into != "" {
			say("--into %s is ignored: pull request pr:#%d proves the merge", l.into, ship.PR)
		}
		if err != nil && !ship.OK {
			prErr = err
		}
	}
	if ship.PR <= 0 || prErr != nil {
		var berr error
		if proof, berr = l.inBase(base, tip); berr != nil && l.head != "" {
			if origin, oerr := l.hasOrigin(); oerr == nil && origin { // the pull request proof runs only with an origin
				// every task branch in one pull request, as recordMerged's ownPRProof requires
				own := taskBranches(filepath.Base(l.task))
				if !slices.Contains(own, l.branch) {
					own = append(own, l.branch)
				}
				m, perr := l.ownPRProof(own, base)
				if perr == nil {
					proof, berr = m.proof(), nil
				} else {
					berr = fmt.Errorf("%w; pull request: %w", berr, perr)
				}
			}
		}
		if berr != nil && prErr != nil {
			err = fmt.Errorf("%w; %w", prErr, berr)
		} else {
			if prErr != nil {
				say("ignoring failed record's pull request (%v): another proof succeeded", prErr)
			}
			err = berr
		}
	}
	if err != nil {
		return err
	}
	if l.branch == l.into {
		return errors.New("it is the --into branch")
	}
	l.proven = true // whether or not git can delete the branch
	if _, err = repo.DoneRun(l.main, "git", "branch", "-D", l.branch); err != nil {
		return err
	}
	if proof != "" {
		say("merge proven through %s", proof)
	}
	say("deleted branch %s (was %s)", l.branch, tip)
	return nil
}

func (l leftover) mergedPR(ship ShipRecord, tip string) error {
	args := []string{"pr", "view", strconv.Itoa(ship.PR), "--json", "state"}
	// a PR horde done recorded (prProof) is origin's, whatever gh's default repository is; horde ship's record names a
	// PR of gh's default repository, where gh pr create opened it
	if ship.Command == "horde done" {
		if name, _, err := l.originGitHub(); err == nil {
			args = append(args, "-R", name)
		}
	}
	out, err := repo.DoneRun(l.main, "gh", args...)
	if err != nil {
		return err
	}
	var pr struct{ State string }
	if err := ghJSON(out, &pr, args...); err != nil {
		return err
	}
	if pr.State != "MERGED" {
		return fmt.Errorf("pull request pr:#%d is %q, not MERGED", ship.PR, pr.State)
	}
	return l.ancestor(tip, ship.PRHead)
}

// defaultBranch is origin's default branch as the server says it now (the local origin/HEAD goes stale and a fetch of
// one branch never refreshes it), else the local origin/HEAD, else origin/main when that ref exists, or "".
func (l leftover) defaultBranch() string {
	name, _ := l.readDefaultBranch()
	return name
}

// readDefaultBranch is defaultBranch; an error says that the server did not answer, so the name is a local guess.
func (l leftover) readDefaultBranch() (string, error) {
	out, err := repo.DoneRun(l.main, "git", "ls-remote", "--symref", "origin", "HEAD")
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
				if name, _, _ := strings.Cut(ref, "\t"); name != "" {
					return name, nil
				}
			}
		}
	}
	// Not --short: with a local branch named origin/dev it prints remotes/origin/dev.
	if ref, rerr := repo.DoneRun(l.main, "git", "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); rerr == nil {
		if name, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ok && name != "" {
			return name, err
		}
	}
	if _, rerr := repo.DoneRun(l.main, "git", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main"); rerr == nil {
		return "main", err
	}
	return "", err
}

func (l leftover) ancestor(commit, of string) error {
	if _, err := repo.DoneRun(l.main, "git", "merge-base", "--is-ancestor", commit, of); err != nil {
		return fmt.Errorf("%s is not proven to be in %s: %w", commit, of, err)
	}
	return nil
}
