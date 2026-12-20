package executor

// horde menu <task dir> [--pick <0-9> | --escape]: shows the open interactive menu (a prompt or dialog agent-deck
// reports as substate interactive-menu) of a task's session-mode Claude executor, or answers it with exactly one
// keypress: a digit or Escape, never text, never Enter, never a second key, and only to the pane last shown. horde send refuses while such a menu is
// open, and a beck's sandbox hides the tmux socket; this is the lead's (and the beck's) only path into tmux. Every
// attempt is a kind=menu row in sends.jsonl with the key and the sha256 of the pane text shown.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

const (
	menuUsage = "usage: horde menu <task dir> [--pick <0-9> | --escape]"
	menuLines = 40
)

// How long, and how often, agent-deck is asked whether the menu closed after the key.
var (
	MenuPollEvery = 250 * time.Millisecond
	MenuPollLimit = 5 * time.Second
)

func RunMenu(args []string, stdout, stderr io.Writer) int {
	key, ok := menuKey(args)
	if !ok {
		fmt.Fprintln(stderr, menuUsage)
		// a usage error names a task when its first argument resolves to one: that attempt is a row too
		if len(args) > 0 {
			if dir, err := menuTaskDir(args[0]); err == nil {
				row := SendRow{Kind: "menu", Result: "refused: usage: " + FoldLines(strings.Join(args[1:], " ")), At: time.Now().UTC().Format(time.RFC3339)}
				if err := AppendSendRow(dir, row); err != nil {
					fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
				}
			}
		}
		return 64
	}
	dir, err := menuTaskDir(args[0])
	if err != nil { // no row: this runs outside a beck's sandbox, so it writes only into a real task directory
		fmt.Fprintln(stderr, "menu: refused:", err)
		return 1
	}
	row := SendRow{Kind: "menu", Key: key}
	code, record := menuRun(dir, key, &row, stdout, stderr)
	if !record {
		return code
	}
	row.At = time.Now().UTC().Format(time.RFC3339)
	if err := AppendSendRow(dir, row); err != nil {
		fmt.Fprintln(stderr, "horde: sends.jsonl not written:", err)
	}
	return code
}

// menuTaskDir resolves a task argument to <main checkout>/.horde/tasks/<ID> of the repository it sits in (symlinks
// resolved), or says why it is not one: a row or a key goes nowhere else.
func menuTaskDir(task string) (string, error) {
	dir, err := report.ResolveTask(task)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	common, err := repo.CommonDirBy(func(args ...string) (string, error) { return repo.DoneRun(".", "git", args...) }, dir)
	if err != nil {
		return "", fmt.Errorf("%s is in no git repository: %w", dir, err)
	}
	// only a repository the owner registered with horde init: a beck can git init a repository of its own, with a
	// worktree entry naming any checkout
	main := filepath.Dir(common)
	if real, err := filepath.EvalSymlinks(main); err == nil {
		main = real
	}
	repos, err := repo.ReadRepos()
	if err != nil {
		return "", fmt.Errorf("the horde init registry cannot be read: %w", err)
	}
	if !slices.ContainsFunc(repos, func(r string) bool { return repo.SamePath(r, main) }) {
		return "", fmt.Errorf("%s is not a repository registered by horde init", main)
	}
	if want := filepath.Join(main, ".horde", "tasks", filepath.Base(dir)); !repo.SamePath(dir, want) {
		return "", fmt.Errorf("%s is not a task directory of its main checkout (%s)", dir, want)
	}
	return dir, nil
}

// menuKey is the tmux key name the arguments ask for ("" to show only); ok false for anything else.
func menuKey(args []string) (key string, ok bool) {
	switch {
	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
		return "", true
	case len(args) == 2 && args[1] == "--escape" && !strings.HasPrefix(args[0], "-"):
		return "Escape", true
	case len(args) == 3 && args[1] == "--pick" && !strings.HasPrefix(args[0], "-") && len(args[2]) == 1 && args[2][0] >= '0' && args[2][0] <= '9':
		return args[2], true
	}
	return "", false
}

// menuRun returns the exit code and whether the attempt is a row: a tree whose own git answers disagree with the
// worktree list (treeError) may not be the task's at all, so nothing is written for it.
func menuRun(dir, key string, row *SendRow, stdout, stderr io.Writer) (int, bool) {
	refuse := func(why string) (int, bool) {
		row.Result = "refused: " + FoldLines(why)
		fmt.Fprintf(stderr, "menu: %s\n", row.Result)
		return 1, true
	}
	sess, r, err := menuSession(dir, row)
	var te treeError
	if errors.As(err, &te) {
		fmt.Fprintf(stderr, "menu: refused: %s\n", FoldLines(err.Error()))
		return 1, false
	}
	if err != nil {
		return refuse(err.Error())
	}
	title := sess.Title
	if title == "" {
		title = sess.ID
	}
	if r.Substate != "interactive-menu" {
		row.Result = "refused: no open menu"
		fmt.Fprintf(stderr, "menu: no open menu in %s\n", title)
		return 1, true
	}
	if !menuLive(r) { // a cached row's substate may be stale: a stopped or reused session gets no key
		return refuse(fmt.Sprintf("agent-deck's row for %s is not live (status %s, source %s)", title, r.Status, r.StatusSource))
	}
	if r.TmuxSession == "" {
		return refuse(fmt.Sprintf("agent-deck names no tmux session for %s", title))
	}
	pane, err := deck.TmuxCapture(r.TmuxSession)
	if err != nil {
		return refuse("the pane cannot be read: " + err.Error())
	}
	pane = lastLines(pane, menuLines)
	sum := sha256.Sum256([]byte(pane))
	row.PaneSHA = hex.EncodeToString(sum[:])
	since := r.WaitingSince
	if since == "" {
		since = "an unknown time"
	}
	fmt.Fprintf(stdout, "menu: %s (session %s) waiting since %s:\n%s", title, sess.ID, since, pane)
	if key == "" {
		row.Result = "shown"
		return 0, true
	}
	// the key goes only to the menu the caller last saw: a pane that differs from the last shown one (or no show yet)
	// is shown now instead, and the pick is repeated after reading it
	if prev := lastShownPane(dir); prev != row.PaneSHA {
		row.Result = "shown (pick refused: the pane differs from the last one shown)"
		fmt.Fprintf(stderr, "menu: refused: the pane above differs from the last one shown by horde menu; read it, then pick again\n")
		return 1, true
	}
	if err := deck.TmuxSendKey(r.TmuxSession, key); err != nil {
		row.Result = "failed: " + FoldLines(err.Error())
		fmt.Fprintf(stderr, "menu: key %s not proven sent: %s; read the menu again before another key\n", key, FoldLines(err.Error()))
		return 1, true
	}
	var lastErr error
	for deadline := time.Now().Add(MenuPollLimit); ; time.Sleep(MenuPollEvery) {
		now, err := readStatusProfileRow(sess)
		lastErr = err
		if err == nil && menuLive(now) && (now.Substate != "interactive-menu" || now.WaitingSince != r.WaitingSince) {
			row.Result = "answered"
			fmt.Fprintf(stdout, "menu: answered (%s)\n", key)
			return 0, true
		}
		if !time.Now().Before(deadline) {
			break
		}
	}
	last := lastLine(pane)
	if after, err := deck.TmuxCapture(r.TmuxSession); err == nil {
		last = lastLine(after)
	}
	why := ""
	if lastErr != nil {
		why = " (agent-deck: " + FoldLines(lastErr.Error()) + ")"
	}
	row.Result = "still open: " + last
	fmt.Fprintf(stderr, "menu: still open after %s%s; the pane's last line: %s\n", key, why, last)
	return 1, true
}

// menuLive: agent-deck's row reflects the session now (live status source) and the session is up.
func menuLive(r StatusProfileRow) bool {
	return r.StatusSource == "live" && (r.Status == "running" || r.Status == "waiting" || r.Status == "idle")
}

// lastShownPane is the pane sha of the last kind=menu row that showed a pane to the caller ("" when none).
func lastShownPane(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "sends.jsonl")) // no file: no show yet, so the pick is refused
	sha := ""
	for _, line := range strings.Split(string(data), "\n") {
		var r SendRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "menu" && strings.HasPrefix(r.Result, "shown") {
			sha = r.PaneSHA
		}
	}
	return sha
}

// menuTree is the task's executor tree and branch: the task branch's worktree as git lists it (never the main checkout,
// no symlink in its path, the stop check's tree that exact path).
func menuTree(dir string) (ex sendExecutor, branch string, err error) {
	ex, err = findSendExecutor(dir)
	if err != nil {
		return ex, "", fmt.Errorf("the executor's session cannot be found: %w", err)
	}
	// the tree must be the task branch's worktree (as horde commit requires), so a stop-check.json naming another tree
	// (a lead's checkout) reaches no other session; dir is <main>/.horde/tasks/<ID> (menuTaskDir)
	wts, err := deck.ListWorktrees(filepath.Dir(filepath.Dir(filepath.Dir(dir))))
	if err != nil {
		return ex, "", err
	}
	wt, err := deck.WorktreeByTask(wts, filepath.Base(dir))
	if err != nil {
		return ex, "", err
	}
	// task/<ID> checked out in the main checkout makes the leads' tree the "worktree": never answer there
	if main := filepath.Dir(filepath.Dir(filepath.Dir(dir))); repo.SamePath(wt.Path, main) || len(wts) > 0 && repo.SamePath(wt.Path, wts[0].Path) {
		return ex, "", fmt.Errorf("the task branch is checked out in the main checkout %s, not in a worktree of its own", wt.Path)
	}
	// a symlink in the listed path (the worktree or a parent replaced by a link) could point anywhere: the path must be
	// its own real path, and the stop check's tree that exact string, before SamePath is trusted anywhere
	if real, err := filepath.EvalSymlinks(wt.Path); err != nil {
		return ex, "", fmt.Errorf("the task worktree path %s is not its own real path: %w", wt.Path, err)
	} else if real != wt.Path {
		return ex, "", fmt.Errorf("the task worktree path %s is not its own real path (%s)", wt.Path, real)
	}
	if ex.tree != wt.Path {
		return ex, "", fmt.Errorf("the executor's tree %s is not the task branch's worktree %s", ex.tree, wt.Path)
	}
	return ex, wt.Branch, nil
}

// treeError: the executor tree's own git answers disagree with the worktree list; refused without a row.
type treeError struct{ error }

func (e treeError) Unwrap() error { return e.error }

// treeAgrees asks the tree itself, with repo.SafeGit (the tree is the executor's): its git common dir must be the task
// dir's and its HEAD the task branch, so a worktrees/<name>/gitdir or a .git file rewritten to point elsewhere fails.
func treeAgrees(dir string, ex sendExecutor, branch string) error {
	env, err := repo.GitConfigEnv(os.Environ(), repo.SafeGit)
	if err != nil {
		return treeError{err}
	}
	git := func(args ...string) (string, error) { return repo.DoneRunEnv(env, ".", "git", args...) }
	own, err := repo.CommonDirBy(git, ex.tree)
	if err != nil {
		return treeError{fmt.Errorf("the executor's tree %s is not a git checkout: %w", ex.tree, err)}
	}
	common, err := repo.CommonDirBy(git, dir)
	if err != nil {
		return treeError{fmt.Errorf("the task's repository cannot be read: %w", err)}
	}
	if !repo.SamePath(own, common) {
		return treeError{fmt.Errorf("the executor's tree %s belongs to %s, not to the task's repository %s", ex.tree, own, common)}
	}
	head, err := git("-C", ex.tree, "symbolic-ref", "HEAD")
	if err != nil {
		return treeError{fmt.Errorf("the executor's tree %s has no branch checked out: %w", ex.tree, err)}
	}
	if head != "refs/heads/"+branch {
		return treeError{fmt.Errorf("the executor's tree %s has HEAD %s, not refs/heads/%s", ex.tree, head, branch)}
	}
	return nil
}

// menuSession is the task's executor session and its agent-deck row, or why it may not be touched: only a
// session-mode task's Claude executor in its own worktree, never the caller's own session (a lead's or the beck's).
func menuSession(dir string, row *SendRow) (deck.DeckSession, StatusProfileRow, error) {
	var none deck.DeckSession
	brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
	if err != nil {
		return none, StatusProfileRow{}, err
	}
	if m := report.ModeRe.FindSubmatch(brief); m == nil || string(m[1]) != "session" {
		return none, StatusProfileRow{}, errors.New("the brief's Mode is not session: a subagent executor runs in the lead's own session")
	}
	ex, branch, err := menuTree(dir)
	row.Head = ex.head
	if err != nil {
		return none, StatusProfileRow{}, err
	}
	if err := treeAgrees(dir, ex, branch); err != nil {
		return none, StatusProfileRow{}, err
	}
	sess, err := deck.ExecutorSession(ex.tree, ex.claude, filepath.Base(dir), ex.byBranch, "the executor's tree "+ex.tree)
	if err == nil && sess.ID == "" {
		err = fmt.Errorf("no agent-deck session uses %s", ex.tree)
	}
	if err != nil {
		return none, StatusProfileRow{}, fmt.Errorf("the executor's session cannot be found: %w", err)
	}
	r, err := readStatusProfileRow(sess)
	if err != nil {
		return none, StatusProfileRow{}, fmt.Errorf("session %s cannot be read: %w", sess.ID, err)
	}
	if r.Tool != "claude" {
		return none, StatusProfileRow{}, fmt.Errorf("session %s is not claude (tool %q)", sess.ID, r.Tool)
	}
	return sess, r, nil
}

// lastLines is the last n lines of a pane after its trailing blank lines, each line ending in a newline.
func lastLines(pane string, n int) string {
	lines := strings.Split(pane, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func lastLine(pane string) string {
	lines := strings.Split(strings.TrimSpace(lastLines(pane, 1)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
