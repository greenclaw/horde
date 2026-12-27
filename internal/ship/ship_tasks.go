package ship

// The ship forms that build the pull request: `horde ship <task>` (push, open, then ship as usual), `--tasks` without a
// number (build one integration pull request) and `--tasks ... <pr>` (ship it, with every per-task gate applied and a
// review of the integrated result required).

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/deck"
	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

// NetTimeout bounds a fetch or a push: a pre-push hook may run checks.
const NetTimeout = 10 * time.Minute

// shipTask is a task that passed every per-task gate; tip is the commit that ships.
type shipTask struct {
	dir, id, main, base, title, summary, branch, tip, note string
	tree                                                   string // the executor's tree the stop check recorded
	checks                                                 int    // how many of preShip's checks ran
	postAccept                                             *postAcceptRecord
	stop                                                   report.StopCheck
	checkNotes                                             []string // the lead checks' passes made on another commit than tip
}

// integrationShip is ship.json of a task shipped through an integration pull request.
type integrationShip struct {
	ShipRecord
	Tasks []string `json:"tasks"`
	Tip   string   `json:"tip"` // the task's own commit: a re-run needs it after the cleanup took the branch
}

// gateTask applies what `horde ship <task> <pr>` applies, with the branch tip in the place of the pull request head.
// pr is the integration pull request being shipped, 0 when there is none yet. reserved is the Ship command value merge or
// pr-merge, "" otherwise: both refuse a dirty or headless stop check and a lead check without a pass on the tip, and merge also holds the tip to the accepted head
// (no post-accept commits), so never a fetch.
// command adds the check that the profile names a ship command.
// bases holds the effective bases this run already resolved (one note per Base line, however many tasks share it).
func gateTask(arg string, pr int, reserved string, command bool, bases baseCache, stderr io.Writer) (t shipTask, err error) {
	t, sc, err := gateChecks(arg, command, stderr)
	if err != nil {
		return t, err
	}
	fail := func(format string, a ...any) (shipTask, error) {
		return t, fmt.Errorf("task %s: "+format, append([]any{t.id}, a...)...)
	}
	brief, err := os.ReadFile(filepath.Join(t.dir, "brief.md"))
	if err != nil {
		return fail("%w", err)
	}
	header, _, _ := strings.Cut(string(brief), "\n## ")
	// a Base branch merged and deleted: origin's default branch
	if t.base, err = bases.base(t.main, header, stderr); err != nil {
		if !mergeBesideOrigin(t.main) {
			return fail("%w", err)
		}
		t.base, _ = briefBaseLine(brief)
	}
	if !usableRef(t.base) {
		return fail("the brief's Base line names no branch")
	}
	first, _, _ := strings.Cut(header, "\n")
	t.title = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(first), "# "), "Task "+t.id+": ")
	if t.branch, t.tip, err = taskTip(t, pr); err != nil {
		return fail("%w", err)
	}
	off := headRuleOff(t.dir, sc)
	if sc.Dirty && !off {
		t.note = dirtyNote
	}
	const again = "; the executor must claim completion again on the new head"
	if why := uncommittedRefusal(reserved, sc); reserved != "" && why != "" {
		return fail("%s", why)
	}
	switch {
	case reserved == mergeCommand && t.tip != sc.Head:
		return fail("its tip is %s but the accepted work is at %s%s", t.tip, sc.Head, again)
	case off && sc.Head == "":
		t.note = "stop-check.json has no head (written by an older binary); the head rule is skipped"
	case off:
		t.note = "the executor's tree had uncommitted changes at the stop check; the head rule is skipped"
	case t.tip != sc.Head:
		refused := "its tip is " + t.tip + " but the accepted work is at " + sc.Head
		profile := filepath.Join(t.main, ".horde", "profile.md")
		globs, regen := PostAcceptPaths(profile), regenPath(profile)
		if len(globs) == 0 && regen == "" {
			return fail("%s", refused+again)
		}
		var reason string
		var lead bool
		// 0: t.tip is the task's branch tip, never the head of integration PR pr
		if t.postAccept, reason, lead = checkPostAccept(t.main, t.base, sc.Head, t.tip, 0, globs, regen); reserved == prMergeCommand {
			reason = mergedInstead(t.main, t.dir, t.branch, t.base, 0, t.tip, reason)
		}
		if lead {
			return fail("%s", reason)
		} else if reason != "" {
			return fail("%s", refused+" ("+reason+")"+again)
		}
	}
	if reserved != "" {
		var whys []string
		if whys, t.checkNotes = leadCheckRefusals(t.dir, t.main, sc, t.tip, t.postAccept); len(whys) > 0 {
			return t, fmt.Errorf("task %s:%s", t.id, reasonList(whys))
		}
	}
	return t, nil
}

// gateChecks resolves the task and its main checkout and runs preShip; its error lists every reason the checks found.
func gateChecks(arg string, command bool, stderr io.Writer) (t shipTask, sc report.StopCheck, err error) {
	if t.dir, err = report.ResolveTask(arg); err != nil {
		return t, sc, fmt.Errorf("task %s: %w", arg, err)
	}
	t.id = filepath.Base(t.dir)
	common, err := repo.CommonDir(t.dir)
	if err != nil {
		return t, sc, fmt.Errorf("task %s: %w", t.id, err)
	}
	t.main = filepath.Dir(common)
	profile := ""
	if command {
		profile = filepath.Join(t.main, ".horde", "profile.md")
	}
	var reasons []string
	if sc, t.summary, reasons, t.checks = preShip(t.dir, profile, stderr); len(reasons) > 0 {
		return t, sc, fmt.Errorf("task %s:%s", t.id, reasonList(reasons))
	}
	t.tree, t.stop = sc.Tree, sc
	return t, sc, nil
}

// shipCheck is `horde ship --check <task>`: every check the one-argument form runs before its push or merge, and
// nothing else: no push, no pull request, no ship command, no merge, no ship.json. The count is preShip's list.
func shipCheck(arg string, stdout, stderr io.Writer) int {
	reserved := reservedCommand(arg)
	t, err := gateTask(arg, 0, reserved, true, baseCache{}, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	if reserved == mergeCommand {
		if why := mergeReady(t, stderr); why != "" {
			return notAccepted(stdout, "task "+t.id+": "+why)
		}
	} else {
		if why, err := gate.ExtraBasesRefusal(t.main, t.base, t.tip); why != "" || err != nil {
			return notAccepted(stdout, "task "+t.id+": "+cmp.Or(why, fmt.Sprint(err)))
		}
		if why, err := checkText(t); why != "" || err != nil {
			return notAccepted(stdout, "task "+t.id+": "+cmp.Or(why, fmt.Sprint(err)))
		}
		t.checks++ // the PR text
	}
	printLines(stdout, "", t.checkNotes)
	fmt.Fprintf(stdout, "ready: %d check(s) passed\n", t.checks)
	return 0
}

// taskTip is the branch named after the task and its tip; no other branch is ever pushed or integrated.
func taskTip(t shipTask, pr int) (branch, tip string, err error) {
	l := leftover{main: t.main}
	if branch, err = l.branchByTask(t.id); err != nil {
		return "", "", err
	}
	if branch != "" {
		if tip, err = l.branchTip(branch); err != nil {
			return "", "", err
		}
	}
	if tip == "" && pr > 0 {
		var rec integrationShip
		if data, err := os.ReadFile(filepath.Join(t.dir, "ship.json")); err == nil && json.Unmarshal(data, &rec) == nil &&
			rec.PR == pr && report.CommitIDRe.MatchString(rec.Tip) {
			tip = rec.Tip
		}
	}
	if tip == "" {
		return "", "", fmt.Errorf("no branch %s found; open the pull request by hand", strings.Join(taskBranches(t.id), " or "))
	}
	return branch, tip, nil
}

// gateTasks gates every task and requires one repository and one base branch.
func gateTasks(args []string, pr int, stderr io.Writer) ([]shipTask, error) {
	var tasks []shipTask
	bases := baseCache{}
	for _, arg := range args {
		t, err := gateTask(arg, pr, "", false, bases, stderr)
		if err != nil {
			return nil, err
		}
		for _, o := range tasks {
			if repo.SamePath(o.dir, t.dir) {
				return nil, fmt.Errorf("task %s is given twice", t.id)
			}
		}
		if len(tasks) > 0 {
			switch first := tasks[0]; {
			case !repo.SamePath(first.main, t.main):
				return nil, fmt.Errorf("task %s is in another repository than task %s", t.id, first.id)
			case first.base != t.base:
				return nil, fmt.Errorf("task %s: its base is %s but the base of task %s is %s; for a task cut from another one, ship the parent first, then the child", t.id, t.base, first.id, first.base)
			}
		}
		if t.note != "" {
			fmt.Fprintf(stderr, "note: task %s: %s\n", t.id, t.note)
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

func notAccepted(stdout io.Writer, why any) int {
	fmt.Fprintf(stdout, "not accepted, nothing was run: %v\n", why)
	return 1
}

// mergedPR is pushAndOpen's refusal of a branch whose pull request is merged and none is open.
type mergedPR int

func (m mergedPR) Error() string { return fmt.Sprintf("already merged as pr:#%d", int(m)) }

// openPR is the number of the open pull request of branch in this repository, 0 when there is none; a merged one and
// no open one is a mergedPR error.
func openPR(main, branch, base string) (int, error) {
	args := []string{"pr", "list", "--head", branch, "--state", "all", "--json", "number,state,baseRefName,isCrossRepository"}
	out, err := repo.DoneRunFor(shipCallTimeout, nil, main, "gh", args...)
	if err != nil {
		return 0, err
	}
	var prs []struct {
		Number            int
		State             string
		BaseRefName       string
		IsCrossRepository bool
	}
	if err := ghJSON(out, &prs, args...); err != nil {
		return 0, err
	}
	merged := 0
	for _, p := range prs {
		switch {
		case p.IsCrossRepository:
		case p.State == "MERGED" && merged == 0:
			merged = p.Number
		case p.State != "OPEN":
		case p.BaseRefName != base:
			return 0, fmt.Errorf("the open pull request pr:#%d of %s targets %s, not %s", p.Number, branch, p.BaseRefName, base)
		default:
			return p.Number, nil
		}
	}
	if merged > 0 {
		return 0, mergedPR(merged)
	}
	return 0, nil
}

// errStopped: a signal arrived after the push and before gh pr create ran.
var errStopped = errors.New("stopped after the push")

// errStoppedNoneListed: a signal arrived during gh pr create and openPR listed no pull request.
var errStoppedNoneListed = errors.New("stopped during pr create; no pull request listed")

// errStoppedAfterCreate: a signal arrived during gh pr create or the post-create openPR retries; created is true
// when gh pr create had already exited 0.
type errStoppedAfterCreate struct {
	err     error
	created bool
}

func (e errStoppedAfterCreate) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return "pull request was created but not yet listed"
}

// errCreateFailed: gh pr create failed without a signal and the single openPR check did not return an open or merged PR.
type errCreateFailed struct {
	branch    string
	createErr error
	listErr   error
}

func (e errCreateFailed) Error() string {
	if e.listErr != nil {
		return fmt.Sprintf("%s is pushed and gh pr create failed (%v); checking whether a pull request was opened failed too: %v", e.branch, e.createErr, e.listErr)
	}
	return fmt.Sprintf("%s is pushed and gh pr create failed (%v); GitHub lists no open pull request yet, check %s before opening another", e.branch, e.createErr, e.branch)
}

func (e errCreateFailed) Unwrap() error { return e.createErr }

// errCreatedMerged: gh pr create succeeded (or failed after creating) and openPR reported the PR already merged.
type errCreatedMerged struct {
	branch    string
	pr        int
	createErr error
}

func (e errCreatedMerged) Error() string {
	if e.createErr != nil {
		return fmt.Sprintf("%s is pushed and gh pr create failed (%v), and GitHub reports it %v", e.branch, e.createErr, mergedPR(e.pr))
	}
	return fmt.Sprintf("pull request pr:#%d for %s was created and is already merged", e.pr, e.branch)
}

// errPushFailed wraps a failed git push so shipBuild can tell the caller the branch may stand on origin.
type errPushFailed struct{ err error }

func (e errPushFailed) Error() string { return e.err.Error() }
func (e errPushFailed) Unwrap() error { return e.err }

var (
	openPRRetries = 3
	openPRWait    = 2 * time.Second // between openPR calls when GitHub lists a new pull request late
)

// errNoPRListed: gh pr create exited 0, yet openPR still listed no pull request after retrying.
type errNoPRListed struct {
	branch string
	err    error
}

func (e errNoPRListed) Error() string {
	if e.err != nil {
		return fmt.Sprintf("GitHub could not list open pull requests for %s after creating it (%v); run the command again", e.branch, e.err)
	}
	return fmt.Sprintf("GitHub lists no open pull request for %s after creating it; run the command again", e.branch)
}

// pushAndOpen pushes branch, never forced, and returns its open pull request, opening one when there is none. stop, when
// given, is asked after the push, after a failed gh pr create, and during post-create openPR retries (wait lets an
// in-flight signal reach the channel).
func pushAndOpen(main, branch, base, title, body string, stop func(wait bool) bool) (int, error) {
	pr, err := openPR(main, branch, base) // before the push: a pull request into another branch refuses it
	if err != nil {
		return 0, err
	}
	if pr == 0 { // the text horde would open it with, before anything goes public
		if why, err := textRefusal(main, title, body); why != "" || err != nil {
			return 0, cmp.Or(err, fmt.Errorf("%s; nothing was pushed: open the pull request yourself with a clean text and run horde ship with its number", why))
		}
	}
	ref := "refs/heads/" + branch
	_, err = repo.DoneRunFor(NetTimeout, nil, main, "git", "push", "-u", "origin", ref+":"+ref)
	if stop != nil && stop(err != nil) { // first: Ctrl-C also kills the push, and its error is not the cause
		return 0, errStopped
	}
	if err != nil {
		return 0, errPushFailed{err}
	}
	if pr > 0 {
		return pr, nil
	}
	if _, err := repo.DoneRun(main, "gh", "pr", "create", "--base", base, "--head", branch, "--title", title, "--body", body); err != nil {
		interrupted := stop != nil && stop(true) // Ctrl-C also kills gh, and its error is not the cause
		pr, perr := openPR(main, branch, base)
		if !interrupted && stop != nil { // Ctrl-C may arrive during openPR itself
			interrupted = stop(perr != nil)
		}
		if pr > 0 && perr == nil {
			return pr, nil // GitHub already opened the pull request before gh failed
		}
		var merged mergedPR
		if errors.As(perr, &merged) {
			return 0, errCreatedMerged{branch: branch, pr: int(merged), createErr: err}
		}
		if interrupted {
			if perr != nil {
				return 0, errStoppedAfterCreate{err: perr}
			}
			return 0, errStoppedNoneListed
		}
		return 0, errCreateFailed{branch: branch, createErr: err, listErr: perr}
	}
	var lastErr error
	for i := 0; ; i++ {
		pr, err = openPR(main, branch, base)
		if pr > 0 && err == nil {
			return pr, nil
		}
		var merged mergedPR
		if errors.As(err, &merged) {
			return 0, errCreatedMerged{branch: branch, pr: int(merged)}
		}
		if stop != nil && stop(err != nil) {
			return 0, errStoppedAfterCreate{err: err, created: true}
		}
		lastErr = err
		if i >= openPRRetries {
			return 0, errNoPRListed{branch: branch, err: lastErr}
		}
		ShipSleep(openPRWait)
		if stop != nil && stop(false) {
			return 0, errStoppedAfterCreate{err: lastErr, created: true}
		}
	}
}

// bareNumber: digits are a pull request number given without what it needs, even when a directory has that name; a
// task named by digits is given by its path.
func bareNumber(a string) bool { return digitsRe.MatchString(a) }

// shipOpen is `horde ship <task>`: the gates, the push and the pull request, then `horde ship <task> <pr>`.
func shipOpen(arg string, keep bool, stdout, stderr io.Writer) int {
	if bareNumber(arg) {
		fmt.Fprintln(stderr, ShipUsage)
		return 64
	}
	reserved := reservedCommand(arg)
	t, err := gateTask(arg, 0, reserved, true, baseCache{}, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	if reserved == mergeCommand { // ship_merge.go
		printLines(stdout, "", t.checkNotes) // with pr-merge RunShip prints them
		return openRecordsBeforeDone([]string{t.dir}, stdout, stderr, func(w io.Writer) int { return shipMerge(t, keep, w, stderr) })
	}
	if why, err := gate.ExtraBasesRefusal(t.main, t.base, t.tip); why != "" || err != nil {
		return notAccepted(stdout, "task "+t.id+": "+cmp.Or(why, fmt.Sprint(err)))
	}
	pr, err := pushAndOpen(t.main, t.branch, t.base, t.title, prBody(t), nil)
	var merged mergedPR
	if errors.As(err, &merged) {
		return notAccepted(stdout, fmt.Sprintf("%v; run horde ship %s %d", err, t.dir, int(merged)))
	}
	var cm errCreatedMerged
	if errors.As(err, &cm) {
		fmt.Fprintf(stderr, "horde: %v; run horde ship %s %d\n", cm, t.dir, cm.pr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "pull request pr:#%d\n", pr)
	args := []string{t.dir, strconv.Itoa(pr)}
	if keep {
		args = append([]string{"--keep"}, args...)
	}
	return shipPR(args, t.base, stdout, stderr)
}

// shipTasks parses what follows --tasks: without --review and --head it builds, with them it ships.
func shipTasks(args []string, keep bool, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, ShipUsage)
		return 64
	}
	var pos []string
	var review, head string
	shipping := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "--review" || a == "--head") && i+1 < len(args):
			v := &review
			if a == "--head" {
				v = &head
			}
			if i++; *v != "" || args[i] == "" {
				return usage()
			}
			*v, shipping = args[i], true
		case a == "" || strings.HasPrefix(a, "-"):
			return usage()
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) < 2 {
		return usage()
	}
	last := pos[len(pos)-1]
	if !shipping {
		if bareNumber(last) { // a pull request number without its review
			return usage()
		}
		return shipBuild(pos, stdout, stderr)
	}
	pr, err := strconv.Atoi(last)
	if err != nil || !digitsRe.MatchString(last) || review == "" || head == "" {
		return usage()
	}
	tasks := pos[:len(pos)-1]
	return openRecordsBeforeDone(tasks, stdout, stderr, func(w io.Writer) int {
		return shipIntegration(tasks, pr, review, head, keep, w, stderr)
	})
}

// openRecordsBeforeDone runs a ship form that prints its own DONE and names each task's open records before that line.
func openRecordsBeforeDone(tasks []string, stdout, stderr io.Writer, ship func(io.Writer) int) int {
	out := &holdDone{w: stdout}
	code := ship(out)
	out.end()
	if code == 0 {
		for _, arg := range tasks {
			dir, err := report.ResolveTask(arg)
			if err != nil {
				openWarning(stderr, err)
				continue
			}
			taskOpenRecords(dir, true, stdout, stderr)
		}
	}
	out.release()
	return code
}

// shipBuild merges every task's tip into a new branch in a scratch worktree and opens one pull request. It never
// resolves a conflict and runs no ship command.
func shipBuild(args []string, stdout, stderr io.Writer) int {
	tasks, err := gateTasks(args, 0, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	main, base := tasks[0].main, tasks[0].base
	if ShipCommand(filepath.Join(main, ".horde", "profile.md")) == mergeCommand {
		return notAccepted(stdout, mergeRefusal(main, ""))
	}
	l := leftover{main: main}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	var dirs, ids, list []string
	for _, t := range tasks {
		// a tip under another task's tip gets no merge commit of its own
		for _, o := range tasks {
			if o.id != t.id && l.ancestor(t.tip, o.tip) == nil {
				return notAccepted(stdout, fmt.Sprintf("task %s: its tip %s is already in the tip of task %s; ship task %s alone", t.id, t.tip, o.id, o.id))
			}
		}
		dirs, ids, list = append(dirs, t.dir), append(ids, t.id), append(list, "- "+t.id+": "+t.title)
	}
	// the fetch updates origin/<base> explicitly so a single-branch clone still sees already-merged tasks
	if err := fetchOriginBranch(NetTimeout, main, base); err != nil {
		return fail(err)
	}
	onto := "refs/remotes/origin/" + base
	if _, err := repo.DoneRun(main, "git", "rev-parse", "--verify", onto); err != nil {
		return fail(err)
	}
	for _, t := range tasks {
		if l.ancestor(t.tip, onto) == nil {
			return notAccepted(stdout, fmt.Sprintf("task %s: its tip %s is already in origin/%s, there is nothing to integrate", t.id, t.tip, base))
		}
	}
	branch := "integration/" + time.Now().UTC().Format("20060102T150405Z")
	switch old, err := l.branchTip(branch); {
	case err != nil:
		return fail(err)
	case old != "": // not ours: the removal below must not take it
		return fail(fmt.Errorf("branch %s already exists; run the command again", branch))
	}
	// From here a signal stops the build after the running step and the removal below runs; signal.Stop comes after
	// it (defers run in reverse). SIGKILL cannot be caught.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	var got os.Signal
	stopped := func(wait bool) bool {
		if got == nil {
			select {
			case got = <-sig:
			default:
				if wait { // a killed child can exit before Go's signal goroutine delivers the process-group signal
					timer := time.NewTimer(50 * time.Millisecond)
					select {
					case got = <-sig:
						timer.Stop()
					case <-timer.C:
					}
				}
			}
		}
		return got != nil
	}
	interrupted := func(what string) int {
		fmt.Fprintf(stderr, "horde: interrupted (%v); %s\n", got, what)
		return 130
	}
	scratch, err := os.MkdirTemp("", "horde-integration-")
	if err != nil {
		return fail(err)
	}
	tree := filepath.Join(scratch, "tree")
	// the pushed branch lives on origin; the local one has served. Only what exists is removed, so every failure counts.
	defer func() {
		left := func(err error) { fmt.Fprintf(stderr, "horde: left behind: %v\n", err) }
		keepDir := ""
		switch wts, err := deck.ListWorktrees(main); {
		case err != nil:
			left(err)
			keepDir = "could not list worktrees"
		case slices.ContainsFunc(wts, func(w deck.WorktreeEntry) bool { return repo.SamePath(w.Path, tree) }):
			// --force unregisters it even when its directory is gone; never prune, which drops every stale entry
			if _, err := repo.DoneRun(main, "git", "worktree", "remove", "--force", tree); err != nil {
				left(err)
				keepDir = "worktree remove failed"
			}
		}
		if keepDir != "" {
			fmt.Fprintf(stderr, "horde: left behind: directory %s kept (%s)\n", scratch, keepDir)
		} else if err := os.RemoveAll(scratch); err != nil {
			left(err)
		}
		if tip, err := l.branchTip(branch); err != nil {
			left(err)
		} else if tip != "" {
			if _, err := repo.DoneRun(main, "git", "branch", "-D", branch); err != nil {
				left(err)
			}
		}
	}()
	// stopped first: Ctrl-C also kills the git child, and its error is not the cause
	_, err = repo.DoneRun(main, "git", "worktree", "add", "-q", "--no-track", "-b", branch, tree, onto)
	if stopped(err != nil) {
		return interrupted("nothing was pushed")
	}
	if err != nil {
		return fail(err)
	}
	for _, t := range tasks {
		// rerere off: a remembered resolution would resolve a conflict
		_, err := repo.DoneRun(tree, "git", "-c", "rerere.enabled=false", "merge", "--no-ff", "-m", "Merge task "+t.id+": "+t.title, t.tip)
		if stopped(err != nil) {
			return interrupted("nothing was pushed")
		}
		if err == nil {
			continue
		}
		files, ferr := repo.DoneRun(tree, "git", "diff", "--name-only", "--diff-filter=U")
		if ferr != nil || files == "" {
			return fail(fmt.Errorf("task %s: %w", t.id, err))
		}
		fmt.Fprintf(stdout, "CONFLICT %s: %s\nbuild the integration branch by hand, then ship it with horde ship --tasks %s <pr> --review <file> --head <sha>\n",
			t.id, strings.ReplaceAll(files, "\n", ", "), strings.Join(dirs, " "))
		return 1
	}
	head, err := repo.DoneRun(tree, "git", "rev-parse", "HEAD")
	if err != nil {
		return fail(err)
	}
	if stopped(false) {
		return interrupted("nothing was pushed")
	}
	pr, err := pushAndOpen(main, branch, base, "Integration: "+strings.Join(ids, ", "), strings.Join(list, "\n"), stopped)
	var afterCreate errStoppedAfterCreate
	if errors.As(err, &afterCreate) {
		if afterCreate.created {
			msg := fmt.Sprintf("%s is on origin and its pull request was created", branch)
			if afterCreate.err != nil {
				msg += fmt.Sprintf(" (could not list it: %v)", afterCreate.err)
			}
			return interrupted(fmt.Sprintf("%s; do not build again: once GitHub lists it, review it and run horde ship --tasks %s <pr> --review <file> --head %s",
				msg, strings.Join(dirs, " "), head))
		}
		return interrupted(fmt.Sprintf("%s is on origin and whether a pull request was opened is unknown: %v", branch, afterCreate.err))
	}
	if errors.Is(err, errStopped) || errors.Is(err, errStoppedNoneListed) { // the push may have reached origin, whatever its exit code
		ref := "refs/heads/" + branch
		switch on, err := repo.DoneRunFor(shipCallTimeout, nil, main, "git", "ls-remote", "origin", ref); {
		case err != nil:
			return interrupted(fmt.Sprintf("%s may be left on origin: %v", branch, err))
		case on == "":
			return interrupted("nothing was pushed")
		}
		if _, err := repo.DoneRunFor(NetTimeout, nil, main, "git", "push", "origin", "--delete", ref); err != nil {
			return interrupted(fmt.Sprintf("%s is left on origin: %v", branch, err))
		}
		if errors.Is(err, errStoppedNoneListed) {
			return interrupted(branch + " was pushed and deleted again; no pull request was listed")
		}
		return interrupted(branch + " was pushed and deleted again; no pull request was opened")
	}
	var cm errCreatedMerged
	if errors.As(err, &cm) {
		return fail(fmt.Errorf("%s; do not build again: review it and run horde ship --tasks %s %d --review <file> --head %s",
			cm.Error(), strings.Join(dirs, " "), cm.pr, head))
	}
	var cf errCreateFailed
	if errors.As(err, &cf) {
		if cf.listErr != nil {
			return fail(fmt.Errorf("%s; check %s on GitHub before building again: if a pull request is listed, review it and run horde ship --tasks %s <pr> --review <file> --head %s",
				cf.Error(), branch, strings.Join(dirs, " "), head))
		}
		return fail(fmt.Errorf("%s is pushed and gh pr create failed (%v); GitHub lists no open pull request yet, check %s before building again",
			branch, cf.createErr, branch))
	}
	var noPR errNoPRListed
	if errors.As(err, &noPR) {
		why := fmt.Sprintf("GitHub lists no open pull request for %s after creating it", branch)
		if noPR.err != nil {
			why = fmt.Sprintf("could not list open pull requests for %s after creating it (%v)", branch, noPR.err)
		}
		return fail(fmt.Errorf("%s; do not build again: once GitHub lists it, review it and run horde ship --tasks %s <pr> --review <file> --head %s",
			why, strings.Join(dirs, " "), head))
	}
	var pushErr errPushFailed
	if errors.As(err, &pushErr) {
		return fail(fmt.Errorf("%w (%s may stand on origin; delete it with: git push origin --delete refs/heads/%s)", pushErr.err, branch, branch))
	}
	if err != nil {
		return fail(err)
	}
	// the pull request is the result: a signal from here on is still caught, so the cleanup above finishes, and ignored
	fmt.Fprintf(stdout, "integration pull request pr:#%d at %s: review it, then run horde ship --tasks %s %d --review <file> --head %s\n",
		pr, head, strings.Join(dirs, " "), pr, head)
	return 0
}
