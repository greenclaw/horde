package gate

// The base check: before a clean verdict, and before it hands a dev-review-gate task to the lead, the gate merges the accepted head with the newest <base> in memory. A conflict
// goes back to the executor as a merge-only round (one "- [merge]" line, no decision file needed at any number), never
// to horde ship; the ship script's own stop on a conflicting pull request stays the last line of defence.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"horde/internal/repo"
)

// MergeRoundHeader heads a merge-only round; it holds no list item, so the round stays merge-only.
const MergeRoundHeader = "# Fix round %d: a merge with the base, written by horde gate\n\n" +
	"The head %.7s does not merge with the base. Resolve it as the line below says, make\n" +
	"one commit, answer it in report.json as a decisions_made entry, run horde report check and claim completion again.\n\n"

// clean is the verdict of clean reviews, or of none when the brief requires none and Ship by gate is on or the task has
// lead checks: the head must merge with the base first, then every lead check must have passed on it (gate_preship.go).
func (g *gateRun) clean(delivered []sentRow, bad int) int {
	ref, paths, err := g.baseCheck()
	switch {
	case g.ctx.Err() != nil:
		fmt.Fprintln(g.stdout, "interrupted")
		return 130
	case err != nil:
		return g.lead("base check: " + err.Error())
	case len(paths) == 0:
		if code, stop := g.preship(delivered, bad); stop {
			return code
		}
		return g.shipByGate()
	}
	return g.mergeConflict(ref, paths, delivered, bad)
}

// baseCheck merges the head with the base in memory: the base ref and the conflicted paths (none: it merges), or why
// the check could not run, on one line.
func (g *gateRun) baseCheck() (string, []string, error) {
	if !usableRef(g.branch) {
		return "", nil, errors.New("the brief's Base line names no branch; write it as Base: <branch> @ <sha>")
	}
	common, err := repo.CommonDir(g.dir)
	if err != nil {
		return "", nil, errors.New(repo.OneLine(err.Error(), 200))
	}
	main := filepath.Dir(common)
	ref, err := baseRef(g.ctx, main, g.branch)
	var paths []string
	if err == nil {
		paths, err = baseConflict(g.ctx, main, ref, g.head)
	}
	if err != nil {
		return "", nil, errors.New(repo.OneLine(err.Error(), 200))
	}
	return ref, paths, nil
}

// mergeConflict hands a head that conflicts with ref to the executor as a merge-only round, or in Mode: subagent to
// the lead.
func (g *gateRun) mergeConflict(ref string, paths []string, delivered []sentRow, bad int) int {
	if g.mode == "subagent" {
		return g.lead(fmt.Sprintf("Mode: subagent: %s conflicts with the head in %s; send the executor a merge round with SendMessage yourself", ref, pathList(paths)))
	}
	line := fmt.Sprintf("- [merge] %s moved and conflicts with your head %s in: %s. Merge %s, keep both sides, diff each resolved "+
		"file against both, rerun every Done-when command, check git merge-tree --write-tree %s HEAD is clean, claim again.\n",
		ref, g.head, pathList(paths), ref, ref)
	return g.fixRound(line, 1, delivered, bad, mergeRound, ref)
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
	full := "refs/heads/" + ref
	if b, ok := strings.CutPrefix(ref, "origin/"); ok {
		full = "refs/remotes/origin/" + b
	}
	out, code, err := gitIn(ctx, main, "merge-tree", "--write-tree", "--name-only", "--no-messages", full, head)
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
	ctx, cancel := context.WithTimeout(ctx, baseTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", main}, args...)...)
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
