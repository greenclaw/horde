package horde

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// moveMain puts one commit on origin/main through a clone.
func moveMain(t *testing.T, r *doneRig, origin, name string) {
	clone := filepath.Join(t.TempDir(), "clone")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Write(t, filepath.Join(clone, name), name+"\n")
	testkit.Git(t, clone, "add", "-A")
	testkit.Git(t, clone, "commit", "-q", "-m", name)
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
}

// squashRig: the task branch has three commits and a merge of origin/main (the stop check's head); PR 7's head is a
// gh pr update-branch merge on top of that tip, and origin/main holds the PR squashed. It returns the PR head.
func squashRig(t *testing.T) (*doneRig, string) {
	r, origin := cherryRig(t)
	for _, f := range []string{"c.txt", "d.txt"} {
		testkit.Write(t, filepath.Join(r.tree, f), f+"\n")
		testkit.Git(t, r.tree, "add", "-A")
		testkit.Git(t, r.tree, "commit", "-q", "-m", f)
	}
	moveMain(t, r, origin, "m1.txt")
	testkit.Git(t, r.tree, "fetch", "-q", "origin")
	testkit.Git(t, r.tree, "merge", "-q", "--no-ff", "-m", "merge main", "origin/main")
	r.head = testkit.Git(t, r.tree, "rev-parse", "HEAD")
	r.stopCheck("claude-1", r.tree)
	testkit.Git(t, r.main, "push", "-q", "origin", r.branch)
	moveMain(t, r, origin, "m2.txt")
	clone := filepath.Join(t.TempDir(), "squash")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Git(t, clone, "checkout", "-q", "-b", "pr", "origin/"+r.branch)
	testkit.Git(t, clone, "merge", "-q", "--no-ff", "-m", "update branch", "origin/main")
	prHead := testkit.Git(t, clone, "rev-parse", "HEAD")
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	testkit.Git(t, clone, "checkout", "-q", "main")
	testkit.Git(t, clone, "merge", "-q", "--squash", "pr")
	testkit.Git(t, clone, "commit", "-q", "-m", "squash (#7)")
	testkit.Git(t, clone, "push", "-q", "origin", "main")
	r.prs(prRow(7, prHead, "main", "o"))
	return r, prHead
}

func prRow(n int, head, base, owner string) string {
	return fmt.Sprintf(`{"number":%d,"headRefOid":%q,"baseRefName":%q,"mergedAt":"2026-12-17T10:0%d:00Z","headRepositoryOwner":{"login":%q}}`, n, head, base, n%10, owner)
}

func (r *doneRig) prs(rows ...string) {
	testkit.Write(r.t, filepath.Join(r.fake, "prs.json"), "["+strings.Join(rows, ",")+"]")
}

func prShipRec(t *testing.T, task string) map[string]any {
	var rec map[string]any
	data, err := os.ReadFile(filepath.Join(task, "ship.json"))
	if err != nil {
		return nil
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestDoneSquashMergedPullRequestProvesTheMerge(t *testing.T) {
	r, prHead := squashRig(t)
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasBranch() || lastOf(out) != "done: ok" || !strings.Contains(out, "done: recorded as merged into pull request pr:#7\n") {
		t.Fatalf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
	rec := prShipRec(t, r.task)
	if rec["pr"] != float64(7) || rec["pr_head"] != prHead || rec["proof"] != "pull request pr:#7" || rec["head"] != r.head {
		t.Errorf("%v", rec)
	}
	if log := r.log(); !strings.Contains(log, "gh pr view 7 --json state -R github.com/o/r") || !strings.Contains(log, "gh pr list -R github.com/o/r --head feature/task/T1 --state merged --limit 1000 --json number,headRefOid,baseRefName,mergedAt,headRepositoryOwner") {
		t.Errorf("%s", log)
	}
}

func TestDoneSquashWithALocalCommitOutsideThePullRequestIsKept(t *testing.T) {
	r, _ := squashRig(t)
	testkit.Write(t, filepath.Join(r.tree, "e.txt"), "e\n")
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "extra")
	extra := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || prShipRec(t, r.task) != nil || !strings.Contains(out, extra) || !strings.Contains(out, "not in pull request pr:#7") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
	if !strings.Contains(out, "done: no record: ") || !strings.Contains(out, "kept branch "+r.branch+": ") {
		t.Errorf("%s", out)
	}
}

func TestDoneSquashWithAFailingGhIsKept(t *testing.T) {
	r, _ := squashRig(t)
	t.Setenv("FAKE_GH_FAIL", "gh: HTTP 502 bad gateway")
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || prShipRec(t, r.task) != nil || !strings.Contains(out, "pull request: ") || !strings.Contains(out, "HTTP 502 bad gateway") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneSquashUnreadableGhAnswerIsKept(t *testing.T) {
	r, _ := squashRig(t)
	testkit.Write(t, filepath.Join(r.fake, "prs.json"), "not json")
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || prShipRec(t, r.task) != nil || !strings.Contains(out, "pull request: gh pr list") || !strings.Contains(out, "unreadable answer") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

// A fork's pull request of the same branch name, or one merged into another base, proves nothing.
func TestDoneSquashForkOrOtherBasePullRequestIsNotAProof(t *testing.T) {
	for name, row := range map[string]func(head string) string{
		"fork":       func(h string) string { return prRow(8, h, "main", "someone-else") },
		"other base": func(h string) string { return prRow(8, h, "release", "o") },
	} {
		t.Run(name, func(t *testing.T) {
			r, prHead := squashRig(t)
			r.prs(row(prHead))
			code, out := horde(t, "done", r.task)
			if code != 1 || !r.hasBranch() || prShipRec(t, r.task) != nil || !strings.Contains(out, "pr:#8") {
				t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
			}
		})
	}
}

// The newest pull request that meets the rules wins; an older one that does not is passed over.
func TestDoneSquashPicksTheNewestProvingPullRequest(t *testing.T) {
	r, prHead := squashRig(t)
	r.prs(prRow(3, r.start, "main", "o"), prRow(7, prHead, "main", "o"))
	code, out := horde(t, "done", r.task)
	if rec := prShipRec(t, r.task); code != 0 || rec == nil || rec["pr"] != float64(7) {
		t.Errorf("%d %v\n%s", code, rec, out)
	}
}

// A task branch deleted by hand earlier: the stop check's head stands in for the tip and the record is written.
func TestDoneSquashWithTheBranchGoneStillRecords(t *testing.T) {
	r, _ := squashRig(t)
	testkit.Git(t, r.main, "worktree", "remove", r.tree)
	testkit.Git(t, r.main, "branch", "-D", r.branch)
	r.sessions()
	code, out := horde(t, "done", r.task)
	if rec := prShipRec(t, r.task); code != 0 || rec == nil || rec["pr"] != float64(7) || !strings.Contains(out, "done: recorded as merged into pull request pr:#7") {
		t.Errorf("%d %v\n%s", code, rec, out)
	}
}

// No origin: the new proof does not run and gh is never asked for pull requests.
func TestDoneWithoutOriginNeverListsPullRequests(t *testing.T) {
	r := newDoneRig(t)
	code, out := horde(t, "done", r.task)
	if code != 1 || strings.Contains(r.log(), "gh pr list") || strings.Contains(out, "pull request:") {
		t.Errorf("%d\n%s\n%s", code, out, r.log())
	}
}

// origin's refs/pull/<n>/head must hold the head gh names; another commit there proves nothing.
func TestDoneSquashPullRequestHeadMissingFromOriginIsNoProof(t *testing.T) {
	r, _ := squashRig(t)
	r.prs(prRow(7, strings.Repeat("ab", 20), "main", "o"))
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || prShipRec(t, r.task) != nil || !strings.Contains(out, "origin's refs/pull/7/head does not hold "+strings.Repeat("ab", 20)) {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

// An origin URL gh cannot be pointed at is no proof, and gh is never asked.
func TestDoneSquashOriginNotOnGitHubIsNoProof(t *testing.T) {
	r, _ := squashRig(t)
	dir := testkit.Git(t, r.main, "config", "--get-regexp", "^url\\..*\\.insteadof$")
	bare := strings.TrimSuffix(strings.TrimPrefix(strings.Fields(dir)[0], "url."), ".insteadof")
	testkit.Git(t, r.main, "remote", "set-url", "origin", bare)
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || strings.Contains(r.log(), "gh pr list") || !strings.Contains(out, "names no HOST/OWNER/REPO for gh") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

// Both task branch names exist and the second holds a commit outside the PR: recordMerged records nothing, so
// deleteBranch must not delete the worktree's branch under the PR proof either.
func TestDoneSquashSecondTaskBranchOutsideThePullRequestKeepsBoth(t *testing.T) {
	r, _ := squashRig(t)
	testkit.Git(t, r.main, "branch", "task/T1", r.branch)
	clone := filepath.Join(t.TempDir(), "second")
	testkit.Git(t, r.main, "worktree", "add", "-q", clone, "task/T1")
	testkit.Git(t, clone, "commit", "-q", "--allow-empty", "-m", "outside")
	testkit.Git(t, r.main, "worktree", "remove", clone)
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || prShipRec(t, r.task) != nil || !strings.Contains(out, "task/T1 has 1 commit(s) not in pull request pr:#7") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

// horde ship's record names a PR of gh's default repository (gh pr create opened it there): no -R on its state check.
func TestDoneShipRecordKeepsGhDefaultRepository(t *testing.T) {
	r, _ := cherryRig(t)
	r.shipped(7)
	code, out := horde(t, "done", r.task)
	if log := r.log(); code != 0 || !strings.Contains(log, "gh pr view 7 --json state\n") || strings.Contains(log, "-R ") {
		t.Errorf("%d\n%s\n%s", code, out, log)
	}
}
