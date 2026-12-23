package horde

// horde commit <task dir> -m <message> [--from <dir>]: commits the lead's post-accept edits in the task's tree, where a
// hook refuses the lead's own git commit, or with --from puts the lead's files there first (commit_from.go). Only paths the profile's Post-accept paths name, only on the accepted head or a descendant
// that horde ship would accept; it stages and commits in that one tree and never pushes.

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
)

const commitUsage = "usage: horde commit <task dir> -m <message> [--from <dir>]"

// runCommit handles `horde commit <task dir> -m <message> [--from <dir>]` for a lead outside the dispatcher's sandbox
// (with HORDE_BECK_REPO set it refuses before any git call). It checks stop-check.json, confirms the tree is the task
// branch's worktree, rejects a repo-local filter/merge driver or any nested repository/submodule, ensures HEAD passes
// ship.PostAcceptRefusal and every changed or untracked path matches Post-accept paths, and disables hooks, fsmonitor,
// pager and signing for every git call (commitGitConfig, --no-verify). It restores the index on failed add/commit and
// never pushes. With --from <dir> (whole files, no deletion/rename, clean tree required) it checks everything first
// (planFrom), writes via os.Root, confirms git add staged exactly those files, rolls back files/dirs/index on failure
// or SIGINT/SIGTERM/SIGHUP before commit (naming any stray .horde-commit-<pid>.tmp or unrecovered path), leaves HEAD
// alone and names both heads if git commit moved HEAD before failing, and prints numstat lines on success. When the
// parent was already seen (executor.SeenHead), the new commit is recorded via executor.RecordSeenHead.
func runCommit(args []string, stdout, stderr io.Writer) int {
	task, msg, from, ok := commitArgs(args)
	if !ok {
		fmt.Fprintln(stderr, commitUsage)
		return 64
	}
	if os.Getenv(beckRepoEnv) != "" { // the sandbox denies the executor's git dir: say so before git does, late
		fmt.Fprintln(stderr, "commit: refused: a dispatcher runs horde commit inside its sandbox, where git cannot write the executor's git dir; "+
			"send the executor a fix round with the docs change (fix-round-<N>.md with a - [docs] line, then horde send <task dir> fix-round-<N>.md)")
		return 1
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: commit: "+format+"\n", a...)
		return 1
	}
	if strings.TrimSpace(msg) == "" {
		return refuse("empty message")
	}
	undo, err := withGitConfig(commitGitConfig)
	if err != nil {
		return refuse("%v", err)
	}
	defer undo()
	dir, err := report.ResolveTask(task)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	sc, problems := report.AcceptCheck(dir, stderr, false)
	status, _ := report.ReportStatus(dir)
	switch {
	case len(problems) > 0:
		return refuse("no accepted head: %s", report.FirstLine(problems[0]))
	case !report.AcceptedStatus(status):
		return refuse("no accepted head: the report says status %q", status)
	case sc.Head == "":
		return refuse("no accepted head: the stop check recorded no head; the executor must claim completion again")
	case sc.Tree == "":
		return refuse("no accepted head: stop-check.json names no tree; the executor must claim completion again")
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	main := filepath.Dir(common)
	// stop-check.json is executor-writable: the tree it names must be the worktree checked out on the task's branch, and
	// every git call runs at that worktree's root (status paths are root-relative, add pathspecs cwd-relative)
	wts, err := deck.ListWorktrees(main)
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	wt, err := deck.WorktreeByTask(wts, filepath.Base(dir))
	if err != nil {
		return refuse("%s", report.FirstLine(err.Error()))
	}
	if top, err := repo.GitOut("-C", sc.Tree, "rev-parse", "--show-toplevel"); err != nil || !repo.SamePath(top, wt.Path) {
		return refuse("the tree %s that stop-check.json names is not the worktree %s of the task branch %s", sc.Tree, wt.Path, wt.Branch)
	}
	tree := wt.Path
	if key, err := repo.RepoDriver(tree); err != nil || key != "" {
		if err != nil {
			return refuse("git config in %s: %s", tree, report.FirstLine(err.Error()))
		}
		return refuse("the repository's own git config defines %s; horde commit runs no filter or merge driver", key)
	}
	head, err := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	if err != nil {
		return refuse("git rev-parse HEAD in %s: %s", tree, report.FirstLine(err.Error()))
	}
	globs := ship.PostAcceptPaths(filepath.Join(main, ".horde", "profile.md"))
	if why := ship.PostAcceptRefusal(main, dir, sc.Head, head, globs); why != "" {
		return refuse("the tree's HEAD %.12s is not the accepted head %.12s or a descendant past it only in Post-accept paths (%s)", head, sc.Head, why)
	}
	// --ignore-submodules=dirty: no child git status inside a nested repository, whose own config could name a filter
	out, err := exec.Command("git", "-C", tree, "status", "--porcelain=v2", "-z", "--untracked-files=all", "--no-renames",
		"--ignore-submodules=dirty").Output()
	if err != nil {
		return refuse("git status in %s: %v", tree, err)
	}
	var paths, outside, nested []string
	for _, e := range strings.Split(string(out), "\x00") {
		var p string
		sub := false
		switch f := strings.Split(e, " "); {
		case e == "":
			continue
		case f[0] == "1" && len(f) >= 9: // 1 XY sub mH mI mW hH hI path; --no-renames: never a "2" entry
			p, sub = strings.Join(f[8:], " "), strings.HasPrefix(f[2], "S")
		case f[0] == "u" && len(f) >= 11: // u XY sub m1 m2 m3 mW h1 h2 h3 path
			p, sub = strings.Join(f[10:], " "), strings.HasPrefix(f[2], "S")
		case f[0] == "?":
			p = e[2:]
			sub = strings.HasSuffix(p, "/") // with --untracked-files=all only a nested repository stays a directory
		default:
			return refuse("git status in %s: unexpected entry %q", tree, repo.FirstRunes(e, 80))
		}
		paths = append(paths, p)
		if sub {
			nested = append(nested, strings.TrimSuffix(p, "/"))
		}
		matched := false
		for _, g := range globs {
			matched = matched || repo.MatchPostAcceptGlob(g, p)
		}
		if !matched {
			outside = append(outside, p)
		}
	}
	// git add and git commit run git inside a submodule under its own config: horde commit commits none
	if len(nested) > 0 {
		return refuse("%s: a nested repository or submodule; horde commit commits none", strings.Join(nested, ", "))
	}
	var lead *leadFiles
	if from != "" {
		if len(paths) > 0 {
			return refuse("the tree %s is not clean (%s); --from commits the lead's files only", tree, strings.Join(paths, ", "))
		}
		if lead, err = planFrom(from, tree, globs); err != nil {
			return refuse("%s", report.FirstLine(err.Error()))
		}
		defer lead.tree.Close()
		paths = lead.paths()
	}
	if len(paths) == 0 {
		return refuse("no changes in %s; put the edited copies into a directory laid out as the repository and add --from <dir>", tree)
	}
	if len(outside) > 0 {
		verb, allowed := "is", "none"
		if len(outside) > 1 {
			verb = "are"
		}
		if len(globs) > 0 {
			allowed = strings.Join(globs, ", ")
		}
		return refuse("%s %s outside Post-accept paths (%s)", strings.Join(outside, ", "), verb, allowed)
	}
	// the executor's index as it is, restored when the add or the commit fails (a hook, signing): its next claim must
	// not find paths staged that it never staged
	index, err := repo.GitOut("-C", tree, "write-tree")
	if err != nil {
		return refuse("the index of %s cannot be saved (unmerged paths?): %s", tree, report.FirstLine(err.Error()))
	}
	failed := func(what string, err error) int {
		why, restored := report.FirstLine(err.Error()), "its index is restored"
		if lead != nil {
			restored = "its index and files are restored"
			if left := lead.undo(); len(left) > 0 {
				restored = "restoring its files failed too, left changed: " + strings.Join(left, ", ")
			}
		}
		var rerr error
		if lead != nil {
			rerr = lead.unstage(tree, head)
		} else {
			_, rerr = repo.GitOut("-C", tree, "read-tree", index)
		}
		if rerr != nil {
			if lead != nil {
				index += " (" + strings.Replace(restored, "index and files are", "files are", 1) + ")"
			}
			return refuse("%s in %s failed (%s), and restoring its index to tree %s failed too: %s", what, tree, why, index, report.FirstLine(rerr.Error()))
		}
		return refuse("%s in %s failed, %s: %s", what, tree, restored, why)
	}
	ctx := context.Background()
	if lead != nil {
		// Ctrl-C reaches git too: its failure, or ctx before the commit, puts the files back; once git has committed, a signal
		// changes nothing
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		if err := lead.write(ctx); err != nil {
			return failed("writing the files", err)
		}
	}
	// literal pathspecs: a path with glob characters stages itself only
	add := exec.Command("git", "-C", tree, "--literal-pathspecs", "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul")
	add.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	if b, err := add.CombinedOutput(); err != nil {
		return failed("git add", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(b))))
	}
	if lead != nil {
		if err := lead.staged(tree, head); err != nil {
			return failed("staging the files", err)
		}
		if err := ctx.Err(); err != nil {
			return failed("git add", fmt.Errorf("interrupted: %w", err))
		}
	}
	seen := executor.SeenHead(dir, head)
	// no hook runs (commitGitConfig, --no-verify); stdin is /dev/null, so a prompt fails instead of waiting
	if _, err := repo.DoneRunFor(commitTimeout, nil, tree, "git", "commit", "-q", "--no-verify", "-m", msg); err != nil {
		// git can fail after it moved HEAD: the old files would then be edits over the new commit
		if now, herr := repo.GitOut("-C", tree, "rev-parse", "HEAD"); lead != nil && herr == nil && now != head {
			return refuse("git commit in %s failed after HEAD moved from %.12s to %.12s, nothing is put back; look at that commit and git status there (%s): %s",
				tree, head, now, strings.Join(paths, ", "), report.FirstLine(err.Error()))
		}
		return failed("git commit", err)
	}
	tip, _ := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	fmt.Fprintf(stdout, "committed %.12s on %s: %d path(s); not pushed\n", tip, wt.Branch, len(paths))
	// the lead has seen its own commit, so horde send must not hold a fix round over it; an executor's commit under it (seen
	// false) or beside it (another parent) stays unseen
	if parent, err := repo.GitOut("-C", tree, "rev-parse", "--verify", "-q", tip+"^"); seen && err == nil && parent == head {
		if err := executor.RecordSeenHead(dir, tip, wt.Branch); err != nil {
			fmt.Fprintf(stderr, "horde: commit: committed, but status.json is not written, so horde send will refuse the next fix round once: %s\n", report.FirstLine(err.Error()))
		}
	}
	if lead != nil {
		stat, err := numstat(tree, head, tip)
		if err != nil {
			fmt.Fprintf(stderr, "horde: commit: committed, but its line counts cannot be read: %s\n", report.FirstLine(err.Error()))
		}
		fmt.Fprint(stdout, stat)
	}
	return 0
}

// commitArgs reads one task dir, one -m and at most one --from, in any order.
func commitArgs(args []string) (task, msg, from string, ok bool) {
	vals := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		_, dup := vals[a]
		switch {
		case (a == "-m" || a == "--from") && i+1 < len(args) && !dup:
			i++
			vals[a] = args[i]
		case task == "" && !strings.HasPrefix(a, "-"):
			task = a
		default:
			return "", "", "", false
		}
	}
	msg, hasMsg := vals["-m"]
	from, hasFrom := vals["--from"]
	return task, msg, from, task != "" && hasMsg && (from != "" || !hasFrom)
}

// commitTimeout bounds git commit.
const commitTimeout = 10 * time.Minute

// commitGitConfig holds for every git process horde commit starts, its own and ship.PostAcceptRefusal's. The executor
// can write the repository's git dir (hooks, config) and the lead runs horde commit with its own rights: no hook, no
// fsmonitor, no pager and no signing program of the repository's may run (repo.SafeGit). A beck is refused (it is not in
// beckExcluded, so it would run sandboxed).
var commitGitConfig = repo.SafeGit

// withGitConfig puts repo.GitConfigEnv's entries for kv into this process's environment and returns the undo. horde
// commit sets them process-wide because ship.PostAcceptRefusal's git calls (a fetch among them) take no env of their
// own and horde commit starts no other program; horde gate passes the same entries to each exec.Cmd instead.
func withGitConfig(kv [][2]string) (func(), error) {
	env, err := repo.GitConfigEnv(os.Environ(), kv)
	if err != nil {
		return nil, err
	}
	var undo []func()
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		old, had := os.LookupEnv(k)
		if !strings.HasPrefix(k, "GIT_CONFIG_") || had && old == v {
			continue
		}
		os.Setenv(k, v)
		undo = append(undo, func() {
			if had {
				os.Setenv(k, old)
			} else {
				os.Unsetenv(k)
			}
		})
	}
	return func() {
		for _, u := range undo {
			u()
		}
	}, nil
}
