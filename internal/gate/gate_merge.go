package gate

// The base check: before a clean verdict, before it hands a dev-review-gate task to the lead, and before it asks the
// lead for a missing dev-review-gate report, the gate merges the accepted head with the newest <base> in memory. A conflict,
// or a head with more than one merge base with origin's <base> (git merges it, GitHub does not: baseNeed), goes back to the executor as a merge-only round (one "- [merge]" line, no decision file needed at any number), never
// to horde ship; the ship script's own stop on a conflicting pull request stays the last line of defence.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
)

// MergeRoundHeader heads a merge-only round; it holds no list item, so the round stays merge-only.
const MergeRoundHeader = "# Fix round %d: a merge with the base, written by horde gate\n\n" +
	"The head %.7s does not merge with the base. Resolve it as the line below says, make\n" +
	"one commit, answer it in report.json as a decisions_made entry, run horde report check with the directory of this task and " + claimAgain + ".\n\n"

// clean is the verdict of clean reviews, or of none when the brief requires none and Ship by gate is on or the task has
// lead checks: the head must merge with the base first, then every lead check must have passed on it (gate_preship.go).
// A conflict only in the profile's Regenerable file is resolved here instead (regenerate), and the run goes on from the
// merge it made.
func (g *gateRun) clean(delivered []sentRow, bad int) int {
	_, profile, _ := g.shipKey()
	regen, err := repo.ParseRegenerable(profile)
	if err != nil {
		return g.lead("Regenerable: " + err.Error())
	}
	ref, need, err := g.baseCheck()
	switch {
	case g.ctx.Err() != nil:
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	case err != nil:
		return g.lead("base check: " + err.Error())
	case need.none():
		return g.afterBase(delivered, bad)
	}
	// Ship command merge has no origin remote, and horde ship's merge form takes no merge commit after acceptance.
	if regen.Path != "" && slices.Equal(need.paths, []string{regen.Path}) && g.mode == "session" && strings.HasPrefix(ref, "origin/") &&
		profileKey(profile, "Ship command") != mergeCommand && treeAt(g.tree, g.head) == nil {
		head, failed, code := g.regenerate(regen, ref)
		switch {
		case code >= 0:
			return code
		case failed == "":
			g.head, g.regenTo = head, head
			return g.afterBase(delivered, bad)
		}
		g.mergeNote = fmt.Sprintf("The gate's regeneration of %s %s; the tree is back at %.7s.\n\n", regen.Path, failed, g.head)
	}
	return g.needsMerge(ref, need, delivered, bad)
}

// mergeCommand is the profile's Ship command for a repository without a remote (ship.mergeCommand).
const mergeCommand = "merge"

// devMissingBase runs the base check when the dev-review-gate report is missing (the lead has yet to run the
// workflow), so a head that needs the base merged in goes back as the merge round before the lead spends a run on it (issue t:#232).
// sent: the merge round (or, in Mode: subagent, the lead line) is out and code is the exit; only when every other kind
// parsed clean (mergeMayGo: a failed kind has no report and holds it back). Otherwise note, appended to the incomplete
// line, names that need or a check that could not run.
func (g *gateRun) devMissingBase(kinds, files []string, delivered []sentRow, bad int) (note string, code int, sent bool) {
	ref, need, err := g.baseCheck()
	switch {
	case g.ctx.Err() != nil:
		fmt.Fprintln(g.stdout, "interrupted")
		return "", 130, true
	case err != nil:
		return "; base check: " + err.Error(), 0, false
	case need.none():
		return "", 0, false
	case mergeMayGo(kinds, files):
		return "", g.needsMerge(ref, need, delivered, bad), true
	}
	return "; base check: " + need.why(ref), 0, false
}

// afterBase is what follows a clean base check: the lead checks, then the ship or the clean line.
func (g *gateRun) afterBase(delivered []sentRow, bad int) int {
	// Re-read after baseCheck/regenerate before preship, the Unproven-base return, or shipByGate acts on the rows.
	if fresh, fbad, ferr := deliveredRows(g.dir); ferr != nil {
		fmt.Fprintf(g.stdout, "gate: incomplete (sends.jsonl: %s)\n", repo.OneLine(ferr.Error(), 200))
		return 2
	} else if fbad > bad {
		return g.lead(fmt.Sprintf("sends.jsonl gained %d unreadable row(s) while the gate ran; one may be a round's delivery: repair or remove them", fbad-bad))
	} else if why := newRoundWhy(delivered, fresh, "while the gate ran"); why != "" {
		return g.lead(why)
	} else {
		delivered, bad = fresh, fbad
	}
	if code, stop := g.preship(delivered, bad); stop {
		return code
	}
	// a Base branch absent from origin may have shipped (a squash proves nothing) or never been pushed: the gate neither
	// ships nor says clean on it; the lead checks, then runs horde ship
	if b := g.effective(); b.Unproven {
		_, profile, _ := g.shipKey()
		g.cleanNotes(profile) // the lead ships by hand: the clean verdict's notes are for that ship
		return g.lead(fmt.Sprintf("%s; nothing ships on an unproven base: check that %s reached %s, then run horde ship %s yourself", b.Note, g.branch, b.Name, repo.ShellWord(g.dir)))
	}
	return g.shipByGate()
}

// baseNeed is why the head needs the base merged in; the zero value: it does not.
type baseNeed struct {
	paths []string // the conflicted paths
	bases int      // merges cleanly, but has this many merge bases (two or more) with origin's base
}

func (n baseNeed) none() bool { return len(n.paths) == 0 && n.bases == 0 }

// why is the need as a clause for the lead.
func (n baseNeed) why(ref string) string {
	if n.bases > 0 {
		return fmt.Sprintf("the head has %d merge bases with %s, which GitHub does not merge", n.bases, ref)
	}
	return fmt.Sprintf("%s conflicts with the head in %s", ref, pathList(n.paths))
}

// baseCheck merges the head with the base (baseBranch: origin's default branch for a Base branch merged and deleted)
// in memory: the base ref and what the head needs, or why the check could not run, on one line.
func (g *gateRun) baseCheck() (string, baseNeed, error) {
	var need baseNeed
	branch := g.baseBranch()
	if !usableRef(branch) {
		return "", need, errors.New("the brief's Base line names no branch; write it as Base: <branch> @ <sha>")
	}
	common, err := repo.CommonDir(g.dir)
	if err != nil {
		return "", need, errors.New(repo.OneLine(err.Error(), 200))
	}
	main := filepath.Dir(common)
	ref, err := baseRef(g.ctx, main, branch)
	if err == nil {
		need.paths, err = baseConflict(g.ctx, main, ref, g.head)
	}
	if err == nil && len(need.paths) == 0 && strings.HasPrefix(ref, "origin/") { // a local merge (Ship command: merge) takes any number
		need.bases, err = extraBases(g.ctx, main, ref, g.head)
	}
	if err != nil {
		return "", baseNeed{}, errors.New(repo.OneLine(err.Error(), 200))
	}
	return ref, need, nil
}

// extraBases is the number of merge bases of ref and head when there is more than one, else 0. A task cut from a parent
// branch that merged the base while the parent was open gets two once the parent has shipped.
func extraBases(ctx context.Context, main, ref, head string) (int, error) {
	out, _, err := gitIn(ctx, main, "merge-base", "--all", head, fullBaseRef(ref))
	if err != nil {
		return 0, fmt.Errorf("git merge-base --all %.7s %s failed (%v)", head, ref, err)
	}
	if n := len(strings.Fields(out)); n > 1 {
		return n, nil
	}
	return 0, nil
}

// extraBasesText says what the executor does about a head with n merge bases with ref; the merge round and horde ship's
// refusal share it.
func extraBasesText(ref, head string, n int) string {
	return fmt.Sprintf("the head %s has %d merge bases with %s: git merges it, but GitHub does not merge a branch with more than one. "+
		"Merge %s once (a merge commit, no rebase)", head, n, ref, ref)
}

// ExtraBasesRefusal is why horde ship must not push head for a pull request into base, "" when it may: the check the
// gate makes, for a ship without a gate run or after the base moved. base is fetched first; a failed git call is an error.
func ExtraBasesRefusal(main, base, head string) (string, error) {
	ctx := context.Background()
	ref, err := baseRef(ctx, main, strings.TrimPrefix(base, "origin/"))
	if err != nil || !strings.HasPrefix(ref, "origin/") {
		return "", err
	}
	n, err := extraBases(ctx, main, ref, head)
	if err != nil || n == 0 {
		return "", err
	}
	return extraBasesText(ref, head, n), nil
}

// needsMerge hands a head that needs ref merged in to the executor as a merge-only round, or in Mode: subagent to the
// lead.
func (g *gateRun) needsMerge(ref string, need baseNeed, delivered []sentRow, bad int) int {
	if g.mode == "subagent" {
		return g.lead("Mode: subagent: " + need.why(ref) + "; send the executor a merge round with SendMessage yourself")
	}
	if need.bases > 0 {
		line := fmt.Sprintf("- [merge] %s, rerun every Done-when command, check git merge-base --all HEAD %s prints one line, claim again.\n",
			extraBasesText(ref, g.head, need.bases), ref)
		return g.fixRound(line, 1, delivered, bad, mergeRound, fmt.Sprintf("%d merge bases with %s", need.bases, ref))
	}
	line := g.mergeNote + fmt.Sprintf("- [merge] %s moved and conflicts with your head %s in: %s. Merge %s, keep both sides, diff each resolved "+
		"file against both, rerun every Done-when command, check git merge-tree --write-tree %s HEAD is clean, claim again.\n",
		ref, g.head, pathList(need.paths), ref, ref)
	return g.fixRound(line, 1, delivered, bad, mergeRound, "conflict with "+ref)
}

// baseRef fetches origin's base branch with an explicit refspec (a single-branch clone or a custom fetch refspec would
// leave origin/<base> stale) and names it. A repository without an origin remote (Ship command: merge) merges into its
// local branch, so that is the base.
func baseRef(ctx context.Context, main, base string) (string, error) {
	remotes, err := repo.GitOut("-C", main, "remote")
	if err != nil {
		return "", fmt.Errorf("git remote failed (%v)", err)
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return base, nil
	}
	if _, _, err := gitIn(ctx, main, "fetch", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base); err != nil {
		return "", fmt.Errorf("git fetch origin %s failed (%v)", base, err)
	}
	return "origin/" + base, nil
}

// baseConflict merges head into ref in memory: the conflicted paths, none when it merges cleanly. --name-only lists a
// path once, whatever its conflicting stages.
func baseConflict(ctx context.Context, main, ref, head string) ([]string, error) {
	out, code, err := gitIn(ctx, main, "merge-tree", "--write-tree", "--name-only", "--no-messages", fullBaseRef(ref), head)
	switch {
	case code == 1: // the tree, then one conflicted path per line
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) < 2 {
			return nil, fmt.Errorf("git merge-tree %s %.7s reports a conflict but names no path", ref, head)
		}
		return lines[1:], nil
	case err != nil:
		return nil, fmt.Errorf("git merge-tree %s %.7s failed (%v)", ref, head, err)
	}
	return nil, nil
}

// fullBaseRef is baseRef's answer as a full ref name: origin/<b> is refs/remotes/origin/<b>, a local branch refs/heads/<b>.
func fullBaseRef(ref string) string {
	if b, ok := strings.CutPrefix(ref, "origin/"); ok {
		return "refs/remotes/origin/" + b
	}
	return "refs/heads/" + ref
}

// maxPaths bounds the paths a merge round or a lead call names; the executor's own merge-tree lists them all.
const maxPaths = 20

// pathList is the conflicted paths, comma-separated, the first maxPaths of them and how many more.
func pathList(paths []string) string {
	if len(paths) <= maxPaths {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:maxPaths], ", "), len(paths)-maxPaths)
}

// baseTimeout bounds one git call of the base check; a variable so that a test can shorten it.
var baseTimeout = repo.DoneTimeout

// gitIn runs git in main under ctx (the gate's signals) and baseTimeout: its stdout and exit code (-1 when it did not
// exit by itself), and an error that carries the first line of git's stderr or says why it was stopped.
func gitIn(ctx context.Context, main string, args ...string) (string, int, error) {
	return gitRun(ctx, main, nil, args...)
}

// gitRun is gitIn with env as the process's environment (nil: the gate's own).
func gitRun(ctx context.Context, main string, env []string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, baseTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", main}, args...)...)
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	ee := (*exec.ExitError)(nil)
	switch {
	case err == nil:
		return string(out), 0, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", -1, fmt.Errorf("timed out after %s", baseTimeout)
	case ctx.Err() != nil:
		return "", -1, errors.New("interrupted")
	case errors.As(err, &ee) && len(ee.Stderr) > 0:
		line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		return string(out), ee.ExitCode(), fmt.Errorf("%w: %s", err, line)
	case errors.As(err, &ee):
		return string(out), ee.ExitCode(), err
	}
	return "", -1, err
}

// usableRef: a name goes to git as an argument and must not read as an option or a refspec.
func usableRef(n string) bool {
	return n != "" && !strings.HasPrefix(n, "-") && !strings.ContainsRune(n, ':')
}

// regenTimeout bounds the profile's regenerate command; a variable so that a test can shorten it.
var regenTimeout = 10 * time.Minute

// RegenRecord is <task dir>/regen.json: the gate merged ref into the claimed head From in the executor's tree,
// regenerated Path and committed To.
type RegenRecord struct {
	From string `json:"from"`
	To   string `json:"to"`
	Path string `json:"path"`
	Ref  string `json:"ref"`
	TS   string `json:"ts"`
}

// regenerate merges ref into the head in the executor's tree, takes the base side of the Regenerable file, runs its
// command and commits the merge. code >= 0 ends the run (the lead, an interrupt); otherwise head is the merge, or
// failed names the step that failed, the tree back at the old head, for the merge round.
func (g *gateRun) regenerate(regen repo.Regenerable, ref string) (head, failed string, code int) {
	// every git process: no hook, fsmonitor, pager or signing program of the executor's repository; only git's own
	// environment carries these, so the command and horde ship start without them
	env, err := repo.GitConfigEnv(os.Environ(), repo.SafeGit)
	if err != nil {
		return "", "could not start (" + err.Error() + ")", -1
	}
	top, _, err := gitRun(g.ctx, g.tree, env, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "could not start (" + repo.OneLine(err.Error(), 200) + ")", -1
	}
	top = strings.TrimSpace(top)
	git := func(args ...string) (string, int, error) { return gitRun(g.ctx, top, env, args...) }
	old := g.head
	fmt.Fprintf(g.stdout, "gate: %s conflicts with %.7s only in %s; regenerating it: %s\n", ref, old, regen.Path, regen.Command)
	step, why := g.resolve(git, top, regen, ref)
	if step == "" {
		head, _, err = git("rev-parse", "HEAD")
		head = strings.TrimSpace(head)
		if err == nil {
			err = treeAt(top, head)
		}
		if err == nil {
			err = repo.WriteJSON(filepath.Join(g.dir, "regen.json"), RegenRecord{From: g.claimed, To: head, Path: regen.Path, Ref: ref, TS: time.Now().UTC().Format(time.RFC3339)})
		}
		if err != nil {
			return "", "", g.lead(fmt.Sprintf("regenerate: the merge is committed, but %s; the tree %s needs a look", repo.OneLine(err.Error(), 200), top))
		}
		fmt.Fprintf(g.stdout, "gate: regenerated %s (merge of %s, %.7s)\n", regen.Path, ref, head)
		return head, "", -1
	}
	if err := restore(top, old, env); err != nil {
		return "", "", g.lead(fmt.Sprintf("regenerate: %s failed (%s), and restoring it failed (%s); the tree %s needs a look", step, why, repo.OneLine(err.Error(), 200), top))
	}
	if g.ctx.Err() != nil {
		fmt.Fprintln(g.stdout, "interrupted")
		return "", "", 130
	}
	return "", "failed at " + step + ": " + why, -1
}

// resolve runs the steps of a regeneration in top: the failed step and why, "" when the merge is committed.
func (g *gateRun) resolve(git func(...string) (string, int, error), top string, regen repo.Regenerable, ref string) (step, why string) {
	// git merge, checkout and add run the filters and merge drivers .gitattributes picks, and the executor can write the
	// repository's config: a driver of its own would run with the lead's rights
	if key, err := repo.RepoDriver(top); err != nil {
		return "config", repo.OneLine(err.Error(), 200)
	} else if key != "" {
		return "config", "the repository's own git config defines " + key + "; the gate runs no filter or merge driver"
	}
	full := "refs/remotes/" + ref
	tree, conflicts, err := repo.MergeTree(top, g.head, full) // the result the resolution is held to, conflict markers included
	switch {
	case err != nil:
		return "merge", repo.OneLine(err.Error(), 200)
	case !slices.Equal(conflicts, []string{regen.Path}):
		return "merge", "the merge now conflicts in " + pathList(conflicts)
	}
	if _, code, err := git("merge", "--no-ff", "--no-commit", full); code != 0 && code != 1 { // 1: the conflict
		return "merge", repo.OneLine(err.Error(), 200)
	}
	if _, _, err := git("rev-parse", "-q", "--verify", "MERGE_HEAD"); err != nil {
		return "merge", "git merge left no merge in progress"
	}
	// merging the base into the task branch: theirs is the base
	if _, _, err := git("checkout", "--theirs", "--", regen.Path); err != nil {
		return "checkout", repo.OneLine(err.Error(), 200)
	}
	if why := g.runRegen(top, regen.Command); why != "" {
		return "command", why
	}
	if _, _, err := git("add", "--", regen.Path); err != nil {
		return "add", repo.OneLine(err.Error(), 200)
	}
	if why := g.keeps(git, regen.Path, full); why != "" {
		return "regenerate", why
	}
	for _, c := range []struct {
		what string
		args []string
	}{
		{"unmerged paths remain: ", []string{"diff", "--name-only", "-z", "--diff-filter=U"}},
		{"the command changed ", []string{"diff", "--name-only", "-z", "--no-renames"}},
		{"the command left untracked ", []string{"ls-files", "-z", "--others", "--exclude-standard"}},
	} {
		out, _, err := git(c.args...)
		if err != nil {
			return "check", repo.OneLine(err.Error(), 200)
		}
		if paths := zPaths(out); len(paths) > 0 {
			return "check", c.what + pathList(paths)
		}
	}
	index, _, err := git("write-tree")
	if err != nil {
		return "check", repo.OneLine(err.Error(), 200)
	}
	out, _, err := git("diff-tree", "-r", "-z", "--name-only", "--no-renames", tree, strings.TrimSpace(index))
	if err != nil {
		return "check", repo.OneLine(err.Error(), 200)
	}
	if extra := slices.DeleteFunc(zPaths(out), func(p string) bool { return p == regen.Path }); len(extra) > 0 {
		return "check", pathList(extra) + " differ from the merge"
	}
	if _, _, err := git("commit", "--no-edit", "--no-verify", "-q"); err != nil {
		return "commit", repo.OneLine(err.Error(), 200)
	}
	return "", ""
}

// runRegen runs the Regenerable command through sh -c in top, in a process group of its own that a signal to the gate
// or regenTimeout stops: why it failed, with its last output line, or "".
func (g *gateRun) runRegen(top, command string) string {
	ctx, cancel := context.WithTimeout(g.ctx, regenTimeout)
	defer cancel()
	out := &headTail{}
	cmd := exec.CommandContext(ctx, "sh", "-c", command) // nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- a command value is the owner's (profile set accepts only none from anyone else), as horde ship runs its Ship command
	cmd.Dir, cmd.Stdout, cmd.Stderr = top, out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = shipWaitDelay
	err := cmd.Run()
	if cmd.Process != nil && ctx.Err() != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // a command that ignored SIGTERM; ESRCH when none is left
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && g.ctx.Err() == nil:
		err = fmt.Errorf("timed out after %s", regenTimeout)
	case g.ctx.Err() != nil:
		err = errors.New("interrupted")
	case errors.Is(err, exec.ErrWaitDelay): // it exited 0; a child kept the pipe open
		err = nil
	}
	if err == nil {
		return ""
	}
	if last := lastLine(out.tail); last != "" {
		return err.Error() + "; last output line: " + repo.OneLine(last, 200)
	}
	return err.Error() + "; no output"
}

// keeps: why the staged regenerated path lost a line the head added to it since its merge-base with ref (the base side
// of the whole file was taken, so a hand-written line of a partly generated file would be gone), or "". Lines the task
// removed are not checked. --text: a file git takes for binary (by content or a -diff attribute) is compared too. The
// result is read from the index, as the diff reads blobs, so a checkout conversion (autocrlf, eol, a smudge filter)
// makes no difference.
func (g *gateRun) keeps(git func(...string) (string, int, error), path, ref string) string {
	mb, _, err := git("merge-base", g.head, ref)
	if err != nil {
		return repo.OneLine(err.Error(), 200)
	}
	diff, _, err := git("diff", "--text", "--no-ext-diff", "--no-textconv", "--no-color", "-U0", strings.TrimSpace(mb), g.head, "--", path)
	if err != nil {
		return repo.OneLine(err.Error(), 200)
	}
	staged, _, err := git("cat-file", "blob", ":"+path)
	if err != nil {
		return repo.OneLine(err.Error(), 200)
	}
	lost := droppedLines(diff, staged)
	if len(lost) == 0 {
		return ""
	}
	return fmt.Sprintf("the result drops %d line(s) the task added to %s (first: %s); merge it by hand", len(lost), path, repo.OneLine(lost[0], 80))
}

// droppedLines are the added lines of a one-file diff (after its first hunk header; whitespace-only lines skipped)
// that are not a whole line of result.
func droppedLines(diff, result string) []string {
	have := map[string]bool{}
	for _, l := range strings.Split(result, "\n") {
		have[l] = true
	}
	var lost []string
	hunks := false
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			hunks = true
		case hunks && strings.HasPrefix(l, "+") && strings.TrimSpace(l[1:]) != "" && !have[l[1:]]:
			lost = append(lost, l[1:])
		}
	}
	return lost
}

// restore puts the tree back at old after a failed regeneration: the merge aborted, the untracked files the command
// left removed (the tree was clean before), and, when a tracked change is still there, a hard reset to old. It runs
// without the gate's context, so an interrupted run restores too.
func restore(top, old string, env []string) error {
	ctx := context.Background()
	if _, _, err := gitRun(ctx, top, env, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		_, _, _ = gitRun(ctx, top, env, "merge", "--abort") // a tree it leaves dirty is reset below
	}
	out, _, err := gitRun(ctx, top, env, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	for _, p := range zPaths(out) {
		if err := os.Remove(filepath.Join(top, p)); err != nil {
			return err
		}
	}
	if treeAt(top, old) == nil {
		return nil
	}
	if _, _, err := gitRun(ctx, top, env, "reset", "--hard", "-q", old); err != nil {
		return err
	}
	return treeAt(top, old)
}

// zPaths are the paths of a -z listing.
func zPaths(out string) []string {
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(p string) bool { return p == "" })
}

// errBaseUnresolved is regenHead's refusal when the effective base could not be read on origin (a failed ls-remote or
// fetch, Base.Err): a later run may succeed, while a new claim would drop what regen.json carries.
var errBaseUnresolved = errors.New("the Base branch could not be resolved on origin")

// regenHead is the head an earlier run's regeneration moved the claimed head sc.Head to (regen.json): "" when there is
// none for this claim; else the head, once the executor's tree is exactly at it and repo.RegenMerged holds for the
// profile's Regenerable path and Post-accept paths; err says why not. base is the effective base (effBase.resolve),
// asked only when the record names another ref than origin's branch of the brief's Base line. Like the stop check, it
// guards against a careless executor, not a cheating one that hand-resolves the conflict, writes regen.json or moves a
// remote tracking ref itself (horde ship fetches and checks the merge's parent again).
func regenHead(dir string, sc report.StopCheck, base func() repo.Base) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "regen.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	var rec RegenRecord
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil {
		return "", err
	}
	if rec.From != sc.Head || rec.To == "" {
		return "", nil // a regeneration of an earlier claim
	}
	common, err := repo.CommonDir(dir)
	if err != nil {
		return "", err
	}
	profile, err := os.ReadFile(filepath.Join(filepath.Dir(common), ".horde", "profile.md"))
	if err != nil {
		return "", err
	}
	regen, err := repo.ParseRegenerable(profile)
	switch {
	case err != nil:
		return "", fmt.Errorf("Regenerable: %w", err)
	case regen.Path != rec.Path:
		return "", fmt.Errorf("it names %s, the profile's Regenerable %q", rec.Path, regen.Path)
	}
	brief, err := os.ReadFile(filepath.Join(dir, "brief.md"))
	if err != nil {
		return "", err
	}
	header, _, _ := strings.Cut(string(brief), "\n## ") // only the header names the branch, as in RunGate
	m := report.BaseBranchRe.FindStringSubmatch(header)
	branch := ""
	if m != nil {
		branch = strings.TrimPrefix(m[1], "origin/")
	}
	if !usableRef(branch) {
		return "", fmt.Errorf("it merged %q, and the brief's Base line names no branch", rec.Ref)
	}
	if rec.Ref != "origin/"+branch {
		if b := base(); rec.Ref != "origin/"+strings.TrimPrefix(b.Name, "origin/") {
			if b.Err != nil { // a network failure is not a bad record
				return "", fmt.Errorf("it merged %q, not origin/%s, and %w (%s)", rec.Ref, branch, errBaseUnresolved, repo.OneLine(b.Err.Error(), 200))
			}
			return "", fmt.Errorf("it merged %q, not origin's branch of the brief's Base line", rec.Ref)
		}
	}
	// treeAt runs git status (filters) and RegenMerged git merge-tree (merge drivers) in the executor's tree
	if key, err := repo.RepoDriver(sc.Tree); err != nil {
		return "", err
	} else if key != "" {
		return "", fmt.Errorf("the repository's own git config defines %s; the gate runs no filter or merge driver", key)
	}
	if err := treeAt(sc.Tree, rec.To); err != nil {
		return "", err
	}
	if err := repo.RegenMerged(sc.Tree, rec.From, rec.To, "refs/remotes/"+rec.Ref, regen.Path, repo.ParsePostAcceptPaths(profile)); err != nil {
		return "", err
	}
	// RegenMerged also accepts a conflict-free base merge or a commit after the merge; regenerate always records the
	// merge commit itself as To and only runs when the merge conflicted in regen.Path.
	merges, err := repo.GitOut("-C", sc.Tree, "rev-list", "--first-parent", "--merges", rec.From+".."+rec.To)
	if err != nil {
		return "", err
	}
	ms := strings.Fields(merges)
	if len(ms) == 0 {
		return "", fmt.Errorf("no merge between %.7s and %.7s", rec.From, rec.To)
	}
	if ms[0] != rec.To {
		return "", fmt.Errorf("it names %.7s, not the merge commit %.7s", rec.To, ms[0])
	}
	b, err := repo.GitOut("-C", sc.Tree, "rev-parse", "--verify", "--quiet", ms[0]+"^2^{commit}")
	if err != nil {
		return "", err
	}
	if _, _, regenerated, err := repo.MergedBase(sc.Tree, rec.From, b, regen.Path, nil); err != nil {
		return "", err
	} else if !regenerated {
		return "", fmt.Errorf("the merge %.7s did not conflict in %s", ms[0], regen.Path)
	}
	return rec.To, nil
}
