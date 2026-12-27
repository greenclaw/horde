package ship

// Ship command: merge, for a repository without a remote: `horde ship <task>` merges the accepted tip into the Base
// branch checked out in the main checkout. No fetch, no push, no tag, no install: installing is the project's own step.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

// mergeCommand is a reserved Ship command value, as prMergeCommand (ship_pr_merge.go) is; every other value is a shell command.
const mergeCommand = "merge"

// mergeRemoteHint ends both refusals of a repository with an origin remote: the profile line is what has to change.
const mergeRemoteHint = "; the profile's `Ship command: merge` is for a repository without a remote: set it with `horde profile set \"Ship command\" none` (the project ships by its own procedure), or propose `pr-merge` there (horde merges the pull request itself; the owner is asked)"

func hasOrigin(main string) (bool, error) {
	remotes, err := repo.GitOut("-C", main, "remote")
	return slices.Contains(strings.Fields(remotes), "origin"), err
}

// mergeRefusal is the PR forms' refusal of Ship command: merge.
func mergeRefusal(main, task string) string {
	if task == "" {
		task = "<task dir>"
	}
	why := "Ship command: merge ships a task without a pull request: run horde ship " + task
	switch origin, err := hasOrigin(main); {
	case err != nil:
		why += fmt.Sprintf(" (whether there is an origin remote is unknown: %v)", err)
	case origin:
		why += mergeRemoteHint
	}
	return why
}

// reservedCommand is the reserved Ship command value (merge or pr-merge) in the profile of arg's repository, "" for any
// other. A task that cannot be resolved is gateTask's to refuse.
func reservedCommand(arg string) string {
	dir, err := report.ResolveTask(arg)
	if err != nil {
		return ""
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		return ""
	}
	if c := ShipCommand(filepath.Join(filepath.Dir(common), ".horde", "profile.md")); c == mergeCommand || c == prMergeCommand {
		return c
	}
	return ""
}

// mergeReady is what Ship command merge needs before it merges t's tip: no origin remote, the brief's Base checked out
// and clean in the main checkout with no merge in progress, and a clean executor tree; "" when all hold.
func mergeReady(t shipTask, stderr io.Writer) string {
	if why := closedRefusal(t.dir); why != "" {
		return why
	}
	// with an origin, horde done proves the merge against origin/<base>, which a local merge never reaches
	switch origin, err := hasOrigin(t.main); {
	case err != nil:
		return fmt.Sprintf("%v", err)
	case origin:
		return fmt.Sprintf("Ship command merge is for a repository without an origin remote, and %s has one; ship through a pull request%s", t.main, mergeRemoteHint)
	}
	branch, err := repo.GitOut("-C", t.main, "symbolic-ref", "--quiet", "--short", "HEAD")
	switch {
	case err != nil && branch == "":
		return fmt.Sprintf("the main checkout %s has no branch checked out (%v), not the brief's Base %s", t.main, err, t.base)
	case branch != t.base:
		return fmt.Sprintf("the main checkout %s has %s checked out, not the brief's Base %s", t.main, branch, t.base)
	}
	st, err := repo.GitOut("-C", t.main, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return fmt.Sprintf("%v", err)
	}
	if st != "" {
		return fmt.Sprintf("the main checkout %s has uncommitted changes to tracked files:\n%s", t.main, st)
	}
	// a merge staged before horde ship (e.g. -s ours --no-commit leaves a clean tree): --abort below must undo only ours
	switch inMerge, err := mergeInProgress(t.main); {
	case err != nil:
		return fmt.Sprintf("%v", err)
	case inMerge:
		return fmt.Sprintf("a merge is in progress in %s; conclude or abort it first", t.main)
	}
	say := func(format string, a ...any) { fmt.Fprintf(stderr, format+"\n", a...) }
	if err := (leftover{tree: t.tree}).checkClean(say); err != nil {
		return fmt.Sprintf("%v", err)
	}
	return ""
}

// shipMerge merges t's tip, which gateTask held to the accepted head, into the main checkout's Base branch.
func shipMerge(t shipTask, keep bool, stdout, stderr io.Writer) int {
	common, err := repo.CommonDir(t.main)
	if err != nil {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	// Non-blocking flock in the git common dir around mergeReady, the merge and its failure path so a second ship never aborts the first.
	lock, err := os.OpenFile(filepath.Join(common, "horde-merge.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	locked := true
	defer func() {
		if locked {
			lock.Close()
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return notAccepted(stdout, "task "+t.id+": another horde ship merge is in progress in "+t.main)
	} else if err != nil {
		fmt.Fprintf(stderr, "horde: lock %s: %v\n", lock.Name(), err)
		return 1
	}
	if why := mergeReady(t, stderr); why != "" {
		return notAccepted(stdout, "task "+t.id+": "+why)
	}
	started := time.Now()
	// --ff: a fast-forward when possible whatever merge.ff says; a hook may run checks, hence the long timeout
	if _, err := repo.DoneRunFor(NetTimeout, nil, t.main, "git", "merge", "--ff", "--no-edit", "-m", "Merge branch '"+t.branch+"'", t.tip); err != nil {
		fmt.Fprintf(stderr, "horde: %s; nothing was shipped\n", mergeFailure(t, err))
		return 1
	}
	head, err := repo.GitOut("-C", t.main, "rev-parse", "HEAD")
	if err != nil {
		fmt.Fprintf(stderr, "horde: merged %s into %s, but %v\n", t.tip, t.base, err)
		return 1
	}
	rec := ShipRecord{Command: mergeCommand, StartedAt: started.Format(time.RFC3339), FinishedAt: time.Now().Format(time.RFC3339),
		LastLine: "DONE", OK: true, Head: head, Proof: t.base}
	if err := repo.WriteJSONMode(filepath.Join(t.dir, "ship.json"), rec, 0o600); err != nil {
		fmt.Fprintf(stderr, "horde: merged %s into %s, but cannot write ship.json: %v\n", t.tip, t.base, err)
		return 1
	}
	// Release the merge lock before cleanup so a second ship is not refused during session/worktree removal.
	locked = false
	_ = lock.Close()
	fmt.Fprintf(stdout, "merged %s into %s\n", t.tip[:min(12, len(t.tip))], t.base)
	if keep {
		fmt.Fprintf(stdout, "cleanup skipped (--keep): run horde done %s when the worktree is no longer needed\n", t.dir)
	} else {
		cleanup(t.dir, stdout) // what it leaves behind is printed and never changes the result of the ship
	}
	fmt.Fprintln(stdout, "DONE")
	return 0
}

// mergeFailure aborts a merge git left in progress and says why it failed; the base branch is where it was unless the
// abort itself failed, which the message then says.
func mergeFailure(t shipTask, mergeErr error) string {
	switch inMerge, err := mergeInProgress(t.main); {
	case err != nil:
		return fmt.Sprintf("the merge of %s into %s failed (%v) and whether git left it in progress is unknown (%v): check %s by hand", t.tip, t.base, mergeErr, err, t.main)
	case !inMerge:
		return fmt.Sprintf("the merge of %s into %s failed: %v", t.tip, t.base, mergeErr)
	}
	unmerged, _ := repo.GitOut("-C", t.main, "diff", "--name-only", "--diff-filter=U")
	if _, err := repo.DoneRun(t.main, "git", "merge", "--abort"); err != nil {
		return fmt.Sprintf("the merge of %s into %s failed (%v) and git merge --abort failed too (%v): %s is mid-merge, resolve it by hand", t.tip, t.base, mergeErr, err, t.main)
	}
	if unmerged != "" {
		return fmt.Sprintf("the merge of %s into %s conflicts in %s; aborted, %s is unchanged", t.tip, t.base, strings.Join(strings.Fields(unmerged), ", "), t.base)
	}
	return fmt.Sprintf("the merge of %s into %s failed: %v; aborted, %s is unchanged", t.tip, t.base, mergeErr, t.base)
}

// mergeInProgress: main has a MERGE_HEAD, found through git since .git may be a file (a separate git dir).
func mergeInProgress(main string) (bool, error) {
	path, err := repo.GitOut("-C", main, "rev-parse", "--git-path", "MERGE_HEAD")
	if err != nil {
		return false, err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(main, path)
	}
	switch _, err := os.Stat(path); {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}
