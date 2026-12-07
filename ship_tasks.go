package main

// The ship forms that build the pull request: `horde ship <task>` (push, open, then ship as usual), `--tasks` without a
// number (build one integration pull request) and `--tasks ... <pr>` (ship it, with every per-task gate applied and a
// review of the integrated result required).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// netTimeout bounds a fetch or a push: a pre-push hook may run checks.
const netTimeout = 10 * time.Minute

var reviewedHeadRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// shipTask is a task that passed every per-task gate; tip is the commit that ships.
type shipTask struct {
	dir, id, main, base, title, summary, branch, tip, note string
	postAccept                                             *postAcceptRecord
}

// integrationShip is ship.json of a task shipped through an integration pull request.
type integrationShip struct {
	shipRecord
	Tasks []string `json:"tasks"`
	Tip   string   `json:"tip"` // the task's own commit: a re-run needs it after the cleanup took the branch
}

// gateTask applies what `horde ship <task> <pr>` applies, with the branch tip in the place of the pull request head.
// pr is the integration pull request being shipped, 0 when there is none yet.
func gateTask(arg string, pr int, stderr io.Writer) (t shipTask, err error) {
	if t.dir, err = resolveTask(arg); err != nil {
		return t, fmt.Errorf("task %s: %w", arg, err)
	}
	t.id = filepath.Base(t.dir)
	fail := func(format string, a ...any) (shipTask, error) {
		return t, fmt.Errorf("task %s: "+format, append([]any{t.id}, a...)...)
	}
	sc, problems := acceptCheck(t.dir, stderr, false)
	if problems = append(reportProblems(t.dir, nil, true, ""), problems...); len(problems) > 0 {
		return fail("%s", strings.Join(problems, "\n"))
	}
	status, summary := reportStatus(t.dir)
	if !acceptedStatus(status) {
		return fail("the executor reports status %s\n%s", status, summary)
	}
	t.summary = summary
	if why := reviewGate(t.dir, sc.Head, sc.Head == "" || sc.Dirty); why != "" {
		return fail("%s", why)
	}
	if why := critiqueRefusal(t.dir); why != "" {
		return fail("%s", why)
	}
	common, err := commonDir(t.dir)
	if err != nil {
		return fail("%w", err)
	}
	t.main = filepath.Dir(common)
	brief, err := os.ReadFile(filepath.Join(t.dir, "brief.md"))
	if err != nil {
		return fail("%w", err)
	}
	header, _, _ := strings.Cut(string(brief), "\n## ")
	if m := headerBaseRe.FindStringSubmatch(header); m != nil {
		t.base = strings.TrimPrefix(m[1], "origin/")
	}
	if !usableRef(t.base) {
		return fail("the brief's Base line names no branch")
	}
	first, _, _ := strings.Cut(header, "\n")
	t.title = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(first), "# "), "Task "+t.id+": ")
	if t.branch, t.tip, err = taskTip(t, pr); err != nil {
		return fail("%w", err)
	}
	switch {
	case sc.Head == "":
		t.note = "stop-check.json has no head (written by an older binary); the head rule is skipped"
	case sc.Dirty:
		t.note = "the executor's tree had uncommitted changes at the stop check; the head rule is skipped"
	case t.tip != sc.Head:
		refused := "its tip is " + t.tip + " but the accepted work is at " + sc.Head
		const again = "; the executor must claim completion again on the new head"
		globs := postAcceptPaths(filepath.Join(t.main, ".horde", "profile.md"))
		if len(globs) == 0 {
			return fail("%s", refused+again)
		}
		var reason string
		if t.postAccept, reason = checkPostAccept(t.main, sc.Head, t.tip, globs); reason != "" {
			return fail("%s", refused+" ("+reason+")"+again)
		}
	}
	return t, nil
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
			rec.PR == pr && commitIDRe.MatchString(rec.Tip) {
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
	for _, arg := range args {
		t, err := gateTask(arg, pr, stderr)
		if err != nil {
			return nil, err
		}
		for _, o := range tasks {
			if samePath(o.dir, t.dir) {
				return nil, fmt.Errorf("task %s is given twice", t.id)
			}
		}
		if len(tasks) > 0 {
			switch first := tasks[0]; {
			case !samePath(first.main, t.main):
				return nil, fmt.Errorf("task %s is in another repository than task %s", t.id, first.id)
			case first.base != t.base:
				return nil, fmt.Errorf("task %s: its base is %s but the base of task %s is %s", t.id, t.base, first.id, first.base)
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

// openPR is the number of the open pull request of branch in this repository, 0 when there is none.
func openPR(main, branch, base string) (int, error) {
	out, err := doneRunFor(shipCallTimeout, nil, main, "gh", "pr", "list", "--head", branch, "--state", "open", "--json", "number,baseRefName,isCrossRepository")
	if err != nil {
		return 0, err
	}
	var prs []struct {
		Number            int
		BaseRefName       string
		IsCrossRepository bool
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return 0, fmt.Errorf("gh pr list --head %s: %w", branch, err)
	}
	for _, p := range prs {
		if p.IsCrossRepository {
			continue
		}
		if p.BaseRefName != base {
			return 0, fmt.Errorf("the open pull request #%d of %s targets %s, not %s", p.Number, branch, p.BaseRefName, base)
		}
		return p.Number, nil
	}
	return 0, nil
}

// pushAndOpen pushes branch, never forced, and returns its open pull request, opening one when there is none.
func pushAndOpen(main, branch, base, title, body string) (int, error) {
	pr, err := openPR(main, branch, base) // before the push: a pull request into another branch refuses it
	if err != nil {
		return 0, err
	}
	ref := "refs/heads/" + branch
	if _, err := doneRunFor(netTimeout, nil, main, "git", "push", "-u", "origin", ref+":"+ref); err != nil {
		return 0, err
	}
	if pr > 0 {
		return pr, nil
	}
	if _, err := doneRun(main, "gh", "pr", "create", "--base", base, "--head", branch, "--title", title, "--body", body); err != nil {
		return 0, fmt.Errorf("%s is pushed but the pull request was not opened: %w", branch, err)
	}
	if pr, err = openPR(main, branch, base); err == nil && pr == 0 {
		err = fmt.Errorf("GitHub lists no open pull request for %s after creating it; run the command again", branch)
	}
	return pr, err
}

// bareNumber: digits are a pull request number given without what it needs, even when a directory has that name; a
// task named by digits is given by its path.
func bareNumber(a string) bool { return digitsRe.MatchString(a) }

// shipOpen is `horde ship <task>`: the gates, the push and the pull request, then `horde ship <task> <pr>`.
func shipOpen(arg string, keep bool, stdout, stderr io.Writer) int {
	if bareNumber(arg) {
		fmt.Fprintln(stderr, shipUsage)
		return 64
	}
	t, err := gateTask(arg, 0, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	profile := filepath.Join(t.main, ".horde", "profile.md")
	if shipCommand(profile) == "" {
		fmt.Fprintf(stderr, "horde: this project has no ship command: set the Ship command line in %s\n", profile)
		return 1
	}
	pr, err := pushAndOpen(t.main, t.branch, t.base, t.title, t.summary+"\n\nTask: "+t.id)
	if err != nil {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "pull request #%d\n", pr)
	args := []string{t.dir, strconv.Itoa(pr)}
	if keep {
		args = append([]string{"--keep"}, args...)
	}
	return runShip(args, stdout, stderr)
}

// shipTasks parses what follows --tasks: without --review and --head it builds, with them it ships.
func shipTasks(args []string, keep bool, stdout, stderr io.Writer) int {
	usage := func() int {
		fmt.Fprintln(stderr, shipUsage)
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
	return shipIntegration(pos[:len(pos)-1], pr, review, head, keep, stdout, stderr)
}

// shipBuild merges every task's tip into a new branch in a scratch worktree and opens one pull request. It never
// resolves a conflict and runs no ship command.
func shipBuild(args []string, stdout, stderr io.Writer) int {
	tasks, err := gateTasks(args, 0, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	main, base := tasks[0].main, tasks[0].base
	fail := func(err error) int {
		fmt.Fprintf(stderr, "horde: %v\n", err)
		return 1
	}
	if _, err := doneRunFor(netTimeout, nil, main, "git", "fetch", "origin"); err != nil {
		return fail(err)
	}
	onto := "refs/remotes/origin/" + base
	if _, err := doneRun(main, "git", "rev-parse", "--verify", onto); err != nil {
		return fail(err)
	}
	var dirs, ids, list []string
	for _, t := range tasks {
		if (leftover{main: main}).ancestor(t.tip, onto) == nil {
			return notAccepted(stdout, fmt.Sprintf("task %s: its tip %s is already in origin/%s, there is nothing to integrate", t.id, t.tip, base))
		}
		// a tip under another task's tip gets no merge commit of its own
		for _, o := range tasks {
			if o.id != t.id && (leftover{main: main}).ancestor(t.tip, o.tip) == nil {
				return notAccepted(stdout, fmt.Sprintf("task %s: its tip %s is already in the tip of task %s; ship task %s alone", t.id, t.tip, o.id, o.id))
			}
		}
		dirs, ids, list = append(dirs, t.dir), append(ids, t.id), append(list, "- "+t.id+": "+t.title)
	}
	// A signal stops the build after the running step, so the deferred removal runs. SIGKILL cannot be caught.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	var got os.Signal
	stopped := func() bool {
		if got == nil {
			select {
			case got = <-sig:
			default:
			}
		}
		return got != nil
	}
	interrupted := func() int {
		fmt.Fprintf(stderr, "horde: interrupted (%v); nothing was pushed\n", got)
		return 130
	}
	scratch, err := os.MkdirTemp("", "horde-integration-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(scratch)
	tree := filepath.Join(scratch, "tree")
	branch := "integration/" + time.Now().UTC().Format("20060102T150405Z")
	switch old, err := (leftover{main: main}).branchTip(branch); {
	case err != nil:
		return fail(err)
	case old != "": // not ours: the removal below must not take it
		return fail(fmt.Errorf("branch %s already exists; run the command again", branch))
	}
	// the pushed branch lives on origin; the local one has served
	drop := func(report io.Writer) {
		for _, a := range [][]string{{"worktree", "remove", "--force", tree}, {"branch", "-D", branch}} {
			if _, err := doneRun(main, "git", a...); err != nil {
				fmt.Fprintf(report, "horde: left behind: %v\n", err)
			}
		}
	}
	if _, err := doneRun(main, "git", "worktree", "add", "-q", "--no-track", "-b", branch, tree, onto); err != nil {
		drop(io.Discard) // a failing checkout hook leaves both behind
		return fail(err)
	}
	defer drop(stderr)
	for _, t := range tasks {
		// rerere off: a remembered resolution would resolve a conflict
		_, err := doneRun(tree, "git", "-c", "rerere.enabled=false", "merge", "--no-ff", "-m", "Merge task "+t.id+": "+t.title, t.tip)
		if stopped() {
			return interrupted()
		}
		if err == nil {
			continue
		}
		files, ferr := doneRun(tree, "git", "diff", "--name-only", "--diff-filter=U")
		if ferr != nil || files == "" {
			return fail(fmt.Errorf("task %s: %w", t.id, err))
		}
		fmt.Fprintf(stdout, "CONFLICT %s: %s\nbuild the integration branch by hand, then ship it with horde ship --tasks %s <pr> --review <file> --head <sha>\n",
			t.id, strings.ReplaceAll(files, "\n", ", "), strings.Join(dirs, " "))
		return 1
	}
	head, err := doneRun(tree, "git", "rev-parse", "HEAD")
	if err != nil {
		return fail(err)
	}
	if stopped() {
		return interrupted()
	}
	pr, err := pushAndOpen(main, branch, base, "Integration: "+strings.Join(ids, ", "), strings.Join(list, "\n"))
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "integration PR #%d at %s: review it, then run horde ship --tasks %s %d --review <file> --head %s\n",
		pr, head, strings.Join(dirs, " "), pr, head)
	return 0
}

// shipIntegration ships an integration pull request, however it was built. Nothing here needs the pull request open or
// its branch present, so a re-run after any failure works.
func shipIntegration(args []string, pr int, review, reviewed string, keep bool, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "horde: "+format+"\n", a...)
		return code
	}
	content, err := os.ReadFile(review)
	if err != nil {
		return notAccepted(stdout, fmt.Sprintf("cannot read the review file: %v", err))
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return notAccepted(stdout, review+" is empty; give the report of the review of the integrated result")
	}
	if !reviewedHeadRe.MatchString(reviewed) {
		return notAccepted(stdout, "--head needs at least 7 characters of the reviewed commit id")
	}
	tasks, err := gateTasks(args, pr, stderr)
	if err != nil {
		return notAccepted(stdout, err)
	}
	main := tasks[0].main
	profile := filepath.Join(main, ".horde", "profile.md")
	command := shipCommand(profile)
	if command == "" {
		return fail(1, "this project has no ship command: set the Ship command line in %s", profile)
	}
	head, waited, refuse, err := readPRHead(main, pr, stderr)
	if err != nil {
		return fail(3, "the head of pull request %d is unknown (%v); refusing to ship on a guess", pr, err)
	}
	if refuse != "" {
		fmt.Fprintln(stdout, refuse)
		return 1
	}
	if why := prTarget(main, pr, tasks[0].base); why != "" {
		return notAccepted(stdout, why)
	}
	if !strings.HasPrefix(head, reviewed) {
		return notAccepted(stdout, fmt.Sprintf("--head %s does not match the head of pull request #%d, %s; review that head", reviewed, pr, head))
	}
	// the pull ref outlives a merged and deleted branch
	if _, err := doneRunFor(netTimeout, nil, main, "git", "fetch", "origin", "refs/pull/"+strconv.Itoa(pr)+"/head"); err != nil {
		return fail(3, "%v", err)
	}
	var ids []string
	for _, t := range tasks {
		if err := (leftover{main: main}).ancestor(t.tip, head); err != nil {
			return notAccepted(stdout, fmt.Sprintf("task %s: its tip %s is not in pull request #%d: %v", t.id, t.tip, pr, err))
		}
		ids = append(ids, t.id)
	}
	if err := recordIntegrationReview(main, pr, head, content); err != nil {
		return fail(1, "the review was not recorded: %v", err)
	}

	command = strings.ReplaceAll(command, "{pr}", strconv.Itoa(pr))
	last := &lastLine{}
	out := &holdDone{w: stdout}
	cmd := exec.Command(shell, "-c", command)
	cmd.Dir = main
	cmd.Env = append(os.Environ(), "HORDE_PR="+strconv.Itoa(pr), "HORDE_PR_HEAD="+head)
	cmd.Stdout = io.MultiWriter(out, last)
	cmd.Stderr = stderr
	started := time.Now()
	runErr := cmd.Run()
	out.end()
	code := 0
	if runErr != nil {
		code = 1
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
			code = cmd.ProcessState.ExitCode()
		} else {
			fmt.Fprintf(stderr, "horde: ship command: %v\n", runErr)
		}
	}
	rec := shipRecord{PR: pr, Command: command, StartedAt: started.Format(time.RFC3339), FinishedAt: time.Now().Format(time.RFC3339),
		Exit: code, LastLine: last.result(), PRHead: head, Waited: waited}
	rec.OK = code == 0 && rec.LastLine == "DONE"
	rec.Head, _ = gitOut("-C", main, "rev-parse", "HEAD")
	written := true
	for _, t := range tasks {
		one := integrationShip{shipRecord: rec, Tasks: ids, Tip: t.tip}
		one.PostAccept = t.postAccept
		path := filepath.Join(t.dir, "ship.json")
		if err := writeJSONMode(path, one, 0o600); err != nil { // last_line is the ship command's own output
			fmt.Fprintf(stderr, "horde: cannot write %s: %v\n", path, err)
			written = false
		}
	}
	switch {
	case code != 0:
		return code
	case !rec.OK:
		return fail(1, "the ship command exited 0 but its last line is %q, not DONE: not shipped", rec.LastLine)
	case !written:
		return 1
	}
	for _, t := range tasks {
		if keep {
			fmt.Fprintf(stdout, "cleanup skipped (--keep): run horde done %s when the worktree is no longer needed\n", t.dir)
			continue
		}
		fmt.Fprintf(stdout, "task %s:\n", t.id)
		cleanup(t.dir, stdout) // what it leaves behind is printed and never changes the result of the ship
	}
	out.release() // the held DONE: after the cleanup lines
	return 0
}

// prTarget refuses a pull request into another branch than the tasks' base, or one from a fork.
func prTarget(main string, pr int, base string) string {
	out, err := doneRunFor(shipCallTimeout, nil, main, "gh", "pr", "view", strconv.Itoa(pr), "--json", "baseRefName,isCrossRepository")
	var info struct {
		BaseRefName       string
		IsCrossRepository bool
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &info)
	}
	switch {
	case err != nil:
		return fmt.Sprintf("the base branch of pull request #%d is unknown (%v)", pr, err)
	case info.IsCrossRepository:
		return fmt.Sprintf("pull request #%d comes from another repository", pr)
	case info.BaseRefName != base:
		return fmt.Sprintf("pull request #%d targets %s, not %s, the base of the tasks", pr, info.BaseRefName, base)
	}
	return ""
}

// recordIntegrationReview keeps the review of the integrated result: a copy and a row under .horde/integrations/<pr>/.
func recordIntegrationReview(main string, pr int, head string, content []byte) error {
	dir := filepath.Join(main, ".horde", "integrations", strconv.Itoa(pr))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	now := time.Now().UTC()
	name, err := createUnique(dir, now.Format("20060102T150405Z")+"-review", content)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(content)
	row, err := json.Marshal(struct {
		TS     string `json:"ts"`
		Head   string `json:"head"`
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	}{now.Format(time.RFC3339), head, name, hex.EncodeToString(sum[:])})
	if err != nil {
		return err
	}
	return appendLine(filepath.Join(dir, "reviews.jsonl"), append(row, '\n'))
}
