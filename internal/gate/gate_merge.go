package gate

// The base check: before a clean verdict the gate merges the accepted head with the newest <base> in memory. A conflict
// goes back to the executor as a merge-only round (one "- [merge]" line, no decision file needed at any number), never
// to horde ship; the ship script's own stop on a conflicting pull request stays the last line of defence.

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"horde/internal/repo"
)

// baseBranchRe is the branch of the brief's "Base: <branch> @ <sha>", as ship/done.go reads it.
var baseBranchRe = regexp.MustCompile(`Base:[ \t]*([^ \t\r\n@]*)`)

// MergeRoundHeader heads a merge-only round; it holds no list item, so the round stays merge-only.
const MergeRoundHeader = "# Fix round %d: a merge with the base, written by horde gate\n\n" +
	"The reviews of %.7s are clean, but the head does not merge with the base. Resolve it as the line below says, make\n" +
	"one commit, answer it in report.json as a decisions_made entry, run horde report check and claim completion again.\n\n"

// clean is the verdict of clean reviews, or of none when the brief requires none and Ship by gate is on: the head must
// merge with the base first.
func (g *gateRun) clean(delivered []sentRow, bad int) int {
	if !usableRef(g.branch) {
		return g.lead("base check: the brief's Base line names no branch; write it as Base: <branch> @ <sha>")
	}
	common, err := repo.CommonDir(g.dir)
	if err != nil {
		return g.lead("base check: " + repo.OneLine(err.Error(), 200))
	}
	main := filepath.Dir(common)
	ref, err := baseRef(main, g.branch)
	if err != nil {
		return g.lead("base check: " + repo.OneLine(err.Error(), 200))
	}
	paths, err := baseConflict(main, ref, g.head)
	switch {
	case err != nil:
		return g.lead("base check: " + repo.OneLine(err.Error(), 200))
	case paths == "":
		return g.shipByGate()
	case g.mode == "subagent":
		return g.lead(fmt.Sprintf("Mode: subagent: %s conflicts with the head in %s; send the executor a merge round with SendMessage yourself", ref, paths))
	}
	line := fmt.Sprintf("- [merge] %s moved and conflicts with your head %s in: %s. Merge %s, keep both sides, diff each resolved "+
		"file against both, rerun every Done-when command, check git merge-tree --write-tree %s HEAD is clean, claim again.\n",
		ref, g.head, paths, ref, ref)
	return g.fixRound(line, 1, delivered, bad, ref)
}

// baseRef fetches origin's base branch with an explicit refspec (a single-branch clone or a custom fetch refspec would
// leave origin/<base> stale) and names it. A repository without an origin remote (Ship command: merge) merges into its
// local branch, so that is the base.
func baseRef(main, base string) (string, error) {
	remotes, err := repo.GitOut("-C", main, "remote")
	if err != nil {
		return "", fmt.Errorf("git remote failed (%v)", err)
	}
	if !slices.Contains(strings.Fields(remotes), "origin") {
		return base, nil
	}
	if _, err := repo.DoneRun(main, "git", "fetch", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base); err != nil {
		line, _, _ := strings.Cut(err.Error(), "\n")
		return "", fmt.Errorf("git fetch origin %s failed (%s)", base, line)
	}
	return "origin/" + base, nil
}

// baseConflict merges head into ref in memory: the conflicted paths, comma-separated, or "" when it merges cleanly.
func baseConflict(main, ref, head string) (string, error) {
	full := "refs/heads/" + ref
	if b, ok := strings.CutPrefix(ref, "origin/"); ok {
		full = "refs/remotes/origin/" + b
	}
	out, err := exec.Command("git", "-C", main, "merge-tree", "--write-tree", "--name-only", "--no-messages", full, head).Output()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 1 {
		// the tree, then one conflicted path per line
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) < 2 {
			return "", fmt.Errorf("git merge-tree %s %.7s reports a conflict but names no path", ref, head)
		}
		return strings.Join(lines[1:], ", "), nil
	}
	if err != nil {
		why := err.Error()
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(ee.Stderr) > 0 {
			why += ": " + strings.TrimSpace(string(ee.Stderr))
		}
		return "", fmt.Errorf("git merge-tree %s %.7s failed (%s)", ref, head, why)
	}
	return "", nil
}

// usableRef: a name goes to git as an argument and must not read as an option or a refspec.
func usableRef(n string) bool {
	return n != "" && !strings.HasPrefix(n, "-") && !strings.ContainsRune(n, ':')
}
