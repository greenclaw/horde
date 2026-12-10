package horde

// horde commit <task dir> -m <message>: commits the lead's post-accept edits in the task's tree, where a hook refuses
// the lead's own git commit. Only paths the profile's Post-accept paths name, only on the accepted head or a descendant
// that horde ship would accept; it stages and commits in that one tree and never pushes.

import (
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"horde/internal/deck"
	"horde/internal/repo"
	"horde/internal/report"
	"horde/internal/ship"
)

const commitUsage = "usage: horde commit <task dir> -m <message>"

func runCommit(args []string, stdout, stderr io.Writer) int {
	var task, msg string
	switch {
	case len(args) == 3 && args[1] == "-m":
		task, msg = args[0], args[2]
	case len(args) == 3 && args[0] == "-m":
		msg, task = args[1], args[2]
	}
	if task == "" || strings.HasPrefix(task, "-") {
		fmt.Fprintln(stderr, commitUsage)
		return 64
	}
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: commit: "+format+"\n", a...)
		return 1
	}
	if strings.TrimSpace(msg) == "" {
		return refuse("empty message")
	}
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
	head, err := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	if err != nil {
		return refuse("git rev-parse HEAD in %s: %s", tree, report.FirstLine(err.Error()))
	}
	globs := ship.PostAcceptPaths(filepath.Join(main, ".horde", "profile.md"))
	if why := ship.PostAcceptRefusal(main, dir, sc.Head, head, globs); why != "" {
		return refuse("the tree's HEAD %.12s is not the accepted head %.12s or a descendant past it only in Post-accept paths (%s)", head, sc.Head, why)
	}
	out, err := exec.Command("git", "-C", tree, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames").Output()
	if err != nil {
		return refuse("git status in %s: %v", tree, err)
	}
	var paths, outside []string
	for _, e := range strings.Split(string(out), "\x00") {
		if len(e) < 4 {
			continue
		}
		p := e[3:] // "XY path"; --no-renames: never a second path
		paths = append(paths, p)
		matched := false
		for _, g := range globs {
			matched = matched || repo.MatchPostAcceptGlob(g, p)
		}
		if !matched {
			outside = append(outside, p)
		}
	}
	if len(paths) == 0 {
		return refuse("no changes in %s", tree)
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
		why := report.FirstLine(err.Error())
		if _, rerr := repo.GitOut("-C", tree, "read-tree", index); rerr != nil {
			return refuse("%s in %s failed (%s), and restoring its index to tree %s failed too: %s", what, tree, why, index, report.FirstLine(rerr.Error()))
		}
		return refuse("%s in %s failed, its index is restored: %s", what, tree, why)
	}
	// literal pathspecs: a path with glob characters stages itself only
	add := exec.Command("git", "-C", tree, "--literal-pathspecs", "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul")
	add.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	if b, err := add.CombinedOutput(); err != nil {
		return failed("git add", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(b))))
	}
	// the tree's own hooks and signing settings apply; stdin is /dev/null, so a prompt fails instead of waiting.
	// ponytail: the repository's shared config and hooks (which the executor can write) run here with the caller's rights,
	// outside a beck's sandbox, as they already do for "git push *" (pre-push) and horde status/ship; turning off
	// core.hooksPath and core.fsmonitor alone would leave filter.*.clean and gpg.program, so nothing is half-closed here.
	if _, err := repo.DoneRunFor(commitTimeout, nil, tree, "git", "commit", "-q", "-m", msg); err != nil {
		return failed("git commit", err)
	}
	tip, _ := repo.GitOut("-C", tree, "rev-parse", "HEAD")
	fmt.Fprintf(stdout, "committed %.12s on %s: %d path(s); not pushed\n", tip, wt.Branch, len(paths))
	return 0
}

// commitTimeout bounds git commit: the tree's pre-commit hook may run checks.
const commitTimeout = 10 * time.Minute
