package horde

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"horde/internal/repo"
	"horde/internal/report"
)

var (
	modeRe       = regexp.MustCompile(`(?m)^Mode:[ \t]*(.*?)[ \t\r]*$`)
	headerBaseRe = regexp.MustCompile(`Base:[ \t]*([^ \t\r\n@]*)`)
)

// doneTimeout bounds one subprocess: ship waits for the cleanup before it prints DONE.
const doneTimeout = 2 * time.Minute

// doneRun starts every program of the cleanup, found on PATH. It returns stdout; the error carries stderr.
func doneRun(dir, name string, args ...string) (string, error) {
	return doneRunEnv(nil, dir, name, args...)
}

// doneRunEnv is doneRun with the program's environment replaced; nil inherits this process's.
func doneRunEnv(env []string, dir, name string, args ...string) (string, error) {
	return doneRunFor(doneTimeout, env, dir, name, args...)
}

// doneRunFor is doneRunEnv under its own timeout; an expired one reads "timed out after <timeout>", not "signal: killed".
func doneRunFor(timeout time.Duration, env []string, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- every caller passes a literal program name; no shell
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 5*time.Second
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if ctx.Err() != nil {
			err = fmt.Errorf("timed out after %s", timeout)
		} else if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		err = fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), err
}

func runDone(args []string, stdout, stderr io.Writer) int {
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
	if !cleanupInto(dir, into, stdout) {
		return 1
	}
	return 0
}

// leftover is what a session-mode task left behind, once every precondition for removing it holds.
type leftover struct {
	task, main, tree string
	branch           string // "" when the worktree was already gone and git no longer lists it
	head             string // the commit the stop check recorded
	session          deckSession
	into             string // horde done --into: a branch the work reached, tried after the brief's base
}

// deckSession is one row of `agent-deck list --json -all`, which names the profile and gives no status.
type deckSession struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Claude  string `json:"claude_session_id"`
	Profile string `json:"profile"`
}

// run calls agent-deck in the session's own profile.
func (s deckSession) run(dir string, args ...string) error {
	if s.Profile != "" {
		args = append([]string{"-p", s.Profile}, args...)
	}
	_, err := doneRun(dir, "agent-deck", args...)
	return err
}

// cleanup removes a finished session-mode task's agent-deck session and worktree, and its branch when the merge is
// proven. It removes nothing unless every precondition holds. It prints one line per action and ends with "done: ok"
// or "done: left <what>"; true means nothing was left.
func cleanup(task string, w io.Writer) bool { return cleanupInto(task, "", w) }

// cleanupInto is cleanup with the branch the work reached (horde done --into) as one more proof for the merge.
func cleanupInto(task, into string, w io.Writer) bool {
	say := func(format string, a ...any) { fmt.Fprintf(w, "cleanup: "+format+"\n", a...) }
	refuse := func(err error) bool {
		fmt.Fprintf(w, "done: left everything: %v\n", err)
		return false
	}
	brief, err := os.ReadFile(filepath.Join(task, "brief.md"))
	if err != nil {
		return refuse(err)
	}
	if m := modeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		fmt.Fprintln(w, "done: subagent task, nothing to clean")
		return true
	}
	header, _, _ := strings.Cut(string(brief), "\n## ")
	base := ""
	if m := headerBaseRe.FindStringSubmatch(header); m != nil {
		base = strings.TrimPrefix(m[1], "origin/")
	}
	baseSHA := ""
	if m := report.BaseRe.FindStringSubmatch(header); m != nil {
		baseSHA = m[1]
	}
	// before findLeftover: the record says "merged", whatever the cleanup can still remove
	recorded := recordMerged(task, baseSHA, base, into, w)
	l, err := findLeftover(task, say)
	if err != nil {
		return refuse(err)
	}
	if into != "" && slices.Contains(append(taskBranches(filepath.Base(task)), l.branch), into) {
		return refuse(fmt.Errorf("--into %s is the task's own branch", into))
	}
	l.into = into
	left := l.remove(base, say)
	if !recorded {
		left = append(left, "ship.json record")
	}
	if len(left) > 0 {
		fmt.Fprintln(w, "done: left "+strings.Join(left, ", "))
		return false
	}
	fmt.Fprintln(w, "done: ok")
	return true
}

type worktreeEntry struct {
	path, branch string
}

func listWorktrees(mainDir string) ([]worktreeEntry, error) {
	list, err := doneRun(mainDir, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var out []worktreeEntry
	for _, block := range strings.Split(list, "\n\n") {
		lines := strings.Split(block, "\n")
		path, ok := strings.CutPrefix(lines[0], "worktree ")
		if !ok {
			continue
		}
		var branch string
		for _, line := range lines[1:] {
			if b, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
				branch = b
			}
		}
		out = append(out, worktreeEntry{path: path, branch: branch})
	}
	return out, nil
}

func worktreeByTask(wts []worktreeEntry, id string) (worktreeEntry, error) {
	var matches []worktreeEntry
	for _, wt := range wts {
		if wt.branch == "feature/task/"+id || wt.branch == "task/"+id {
			matches = append(matches, wt)
		}
	}
	switch len(matches) {
	case 0:
		return worktreeEntry{}, fmt.Errorf("the executor's tree is unknown: no worktree for branch feature/task/%s or task/%s", id, id)
	case 1:
		return matches[0], nil
	default:
		return worktreeEntry{}, fmt.Errorf("multiple worktrees match task %s: %s and %s", id, matches[0].path, matches[1].path)
	}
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
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return doneRun(".", "git", args...) }, task)
	if err != nil {
		return l, err
	}
	l.main = filepath.Dir(common)
	wts, err := listWorktrees(l.main)
	if err != nil {
		return l, err
	}
	if l.tree == "" {
		wt, err := worktreeByTask(wts, id)
		if err != nil {
			return l, err
		}
		l.tree, l.branch = wt.path, wt.branch
	}
	treeDesc := fmt.Sprintf("the recorded tree %s", l.tree)
	if byBranch {
		treeDesc = fmt.Sprintf("the tree on branch %s", l.branch)
	}
	if samePath(l.tree, l.main) {
		return l, fmt.Errorf("%s is the main checkout", treeDesc)
	}
	if own, err := doneRun(".", "git", "rev-parse", "--show-toplevel"); err == nil && samePath(own, l.tree) {
		return l, fmt.Errorf("%s is the caller's working tree", treeDesc)
	}
	listed := false
	for _, wt := range wts {
		if samePath(wt.path, l.tree) {
			listed = true
			l.branch = wt.branch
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
	l.session, err = executorSession(l.tree, sc.Session, id, byBranch, treeDesc)
	return l, err
}

// checkClean refuses a tree with anything uncommitted, untracked files included whatever the git config hides.
func (l leftover) checkClean(say func(string, ...any)) error {
	if _, err := os.Stat(l.tree); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	out, err := doneRun(l.tree, "git", "status", "--porcelain", "--untracked-files=normal")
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

// executorSession finds the agent-deck session of the executor, in any profile: by its Claude session id, else the one
// session in the tree titled with the task id. On the branch fallback, the path alone identifies the session.
// The zero value means no session uses the tree.
func executorSession(tree, claude, id string, byBranch bool, treeDesc string) (deckSession, error) {
	var none deckSession
	out, err := doneRun(".", "agent-deck", "list", "--json", "-all")
	if err != nil {
		return none, err
	}
	var all, found []deckSession
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return none, fmt.Errorf("agent-deck list --json: %w", err)
	}
	for _, s := range all {
		if claude != "" && s.Claude == claude {
			found = append(found, s)
		}
	}
	if len(found) == 0 {
		for _, s := range all {
			if samePath(s.Path, tree) && (byBranch || s.Title == id) {
				found = append(found, s)
			}
		}
	}
	if len(found) > 1 {
		return none, fmt.Errorf("agent-deck sessions %s and %s both match the executor", found[0].ID, found[1].ID)
	}
	if len(found) == 1 {
		none = found[0]
		if none.ID == os.Getenv("AGENTDECK_INSTANCE_ID") {
			return none, fmt.Errorf("agent-deck session %s is this session", none.ID)
		}
		if !samePath(none.Path, tree) { // remove would delete that session's tree, which nobody checked
			return none, fmt.Errorf("agent-deck session %s is in %s, not in %s", none.ID, none.Path, treeDesc)
		}
	}
	for _, s := range all {
		if s.ID != none.ID && samePath(s.Path, tree) {
			return none, fmt.Errorf("agent-deck session %s (%s) also uses %s", s.ID, s.Title, tree)
		}
	}
	return none, nil
}

// remove deletes the session, the worktree and the proven branch, in that order, and returns what is left.
func (l leftover) remove(base string, say func(string, ...any)) []string {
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
		session, err := tmuxPaneInTree(l.tree)
		switch {
		case noTmux(err):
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
		stopErr := l.session.run(l.main, "session", "stop", id)
		if stopErr == nil {
			say("stopped agent-deck session %s", id)
		}
		if err := l.checkClean(say); err != nil { // it may have written until it stopped
			return all(err)
		}
		if err := l.session.run(l.main, "remove", id); err != nil {
			if stopErr != nil {
				say("%v", stopErr)
			}
			return all(err)
		}
		say("removed agent-deck session %s", id)
		l.session = deckSession{}
	}
	if _, err := os.Stat(l.tree); err == nil {
		if _, err := doneRun(l.main, "git", "worktree", "remove", l.tree); err != nil {
			return all(err)
		}
		say("removed worktree %s", l.tree)
	} else {
		say("worktree %s is gone", l.tree)
	}
	var left []string
	if _, err := doneRun(l.main, "git", "worktree", "prune"); err != nil {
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
func (l leftover) deleteBranch(base string, say func(string, ...any)) error {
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
	var ship shipRecord
	var proof string // how the merge was proven when the base's ancestry did not (done_cherry.go)
	if data, err := os.ReadFile(filepath.Join(l.task, "ship.json")); err == nil {
		_ = json.Unmarshal(data, &ship) // unreadable: no pull request, the base has to prove the merge
	}
	if ship.PR > 0 {
		err = l.mergedPR(ship, tip)
		if err == nil && l.into != "" {
			say("--into %s is ignored: pull request %d proves the merge", l.into, ship.PR)
		}
	} else {
		proof, err = l.inBase(base, tip)
	}
	if err != nil {
		return err
	}
	if l.branch == l.into {
		return errors.New("it is the --into branch")
	}
	if _, err = doneRun(l.main, "git", "branch", "-D", l.branch); err != nil {
		return err
	}
	if proof != "" {
		say("merge proven through %s", proof)
	}
	say("deleted branch %s (was %s)", l.branch, tip)
	return nil
}

func (l leftover) mergedPR(ship shipRecord, tip string) error {
	out, err := doneRun(l.main, "gh", "pr", "view", strconv.Itoa(ship.PR), "--json", "state")
	if err != nil {
		return err
	}
	var pr struct{ State string }
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return fmt.Errorf("gh pr view %d: %w", ship.PR, err)
	}
	if pr.State != "MERGED" {
		return fmt.Errorf("pull request %d is %q, not MERGED", ship.PR, pr.State)
	}
	return l.ancestor(tip, ship.PRHead)
}

// defaultBranch is origin's default branch as the server says it now (the local origin/HEAD goes stale and a fetch of
// one branch never refreshes it), else the local origin/HEAD, else origin/main when that ref exists, or "".
func (l leftover) defaultBranch() string {
	if out, err := doneRun(l.main, "git", "ls-remote", "--symref", "origin", "HEAD"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
				if name, _, _ := strings.Cut(ref, "\t"); name != "" {
					return name
				}
			}
		}
	}
	// Not --short: with a local branch named origin/dev it prints remotes/origin/dev.
	if ref, err := doneRun(l.main, "git", "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		if name, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ok && name != "" {
			return name
		}
	}
	if _, err := doneRun(l.main, "git", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main"); err == nil {
		return "main"
	}
	return ""
}

func (l leftover) ancestor(commit, of string) error {
	if _, err := doneRun(l.main, "git", "merge-base", "--is-ancestor", commit, of); err != nil {
		return fmt.Errorf("%s is not proven to be in %s: %w", commit, of, err)
	}
	return nil
}

// tmuxPaneInTree returns a session with a pane at or below tree, including panes agent-deck no longer lists.
func tmuxPaneInTree(tree string) (string, error) {
	// Without TMUX, tmux asks the server agent-deck uses ($TMUX_TMPDIR or the default socket), not the one done runs inside.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "TMUX=") })
	out, err := doneRunEnv(env, ".", "tmux", "-u", "list-panes", "-a", "-F", "#{pane_dead}\t#{session_name}\t#{pane_current_path}")
	if err != nil {
		return "", err
	}
	if out == "" {
		return "", nil
	}
	root := realPath(tree)
	for _, line := range strings.Split(out, "\n") {
		dead, rest, _ := strings.Cut(line, "\t")
		if dead == "1" { // remain-on-exit keeps an exited pane, with an empty path
			continue
		}
		session, pane, ok := strings.Cut(rest, "\t")
		if dead != "0" || !ok || session == "" || pane == "" {
			return "", fmt.Errorf("cannot parse tmux pane line %q", line)
		}
		pane = realPath(pane)
		if pane == root || strings.HasPrefix(pane, root+string(filepath.Separator)) {
			return session, nil
		}
	}
	return "", nil
}

// noTmux reports whether the error proves there is no tmux server to hold a pane; any other failure proves nothing.
func noTmux(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return errors.Is(err, exec.ErrNotFound) || strings.Contains(msg, "no server running") ||
		strings.Contains(msg, "error connecting to") && strings.Contains(msg, "No such file or directory")
}

// samePath reports whether two paths name the same place; a path that no longer exists is resolved through its parent.
func samePath(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(x, y)
	}
	return realPath(a) == realPath(b)
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(realPath(parent), filepath.Base(p))
	}
	return p
}
