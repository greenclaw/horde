package horde

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// cherryRig adds a bare origin holding main, and a clone that moves main on and cherry-picks the task's commits onto it.
func cherryRig(t *testing.T) (*doneRig, string) {
	r := newDoneRig(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.main, "init", "-q", "--bare", origin)
	testkit.Git(t, r.main, "remote", "add", "origin", origin)
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	testkit.Git(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	// gh -R needs origin's GitHub name (horde done's pull request proof); git reaches the bare repository through insteadOf
	testkit.Git(t, r.main, "remote", "set-url", "origin", "git@github.com:o/r.git")
	testkit.Git(t, r.main, "config", "url."+origin+".insteadOf", "git@github.com:o/r.git")
	return r, origin
}

// pick moves origin/main on by one commit, then cherry-picks the task branch's commits (revs) onto it.
func pick(t *testing.T, r *doneRig, origin string, revs ...string) {
	clone := filepath.Join(t.TempDir(), "clone")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Git(t, clone, "fetch", "-q", r.main, r.branch)
	testkit.Write(t, filepath.Join(clone, "other.txt"), "o\n")
	testkit.Git(t, clone, "add", "-A")
	testkit.Git(t, clone, "commit", "-q", "-m", "other")
	testkit.Git(t, clone, append([]string{"cherry-pick"}, revs...)...)
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
}

func TestDoneCherryPickedBranchIsDeleted(t *testing.T) {
	r, origin := cherryRig(t)
	pick(t, r, origin, r.head)
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasBranch() || !strings.Contains(out, "merge proven through origin/main (patch equivalence)") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneCherryWithAnUnpickedCommitIsKept(t *testing.T) {
	r, origin := cherryRig(t)
	pick(t, r, origin, r.head)
	testkit.Write(t, filepath.Join(r.tree, "c.txt"), "c\n")
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "extra")
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || !strings.Contains(out, "1 commit(s) are not in refs/remotes/origin/main") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneCherryNeverProvesABranchWithAMergeCommit(t *testing.T) {
	r, origin := cherryRig(t)
	testkit.Git(t, r.main, "branch", "side", "main")
	testkit.Git(t, r.tree, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	testkit.Git(t, r.tree, "commit", "-q", "--allow-empty", "-m", "after")
	pick(t, r, origin, r.head)
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneIntoProvesThroughTheNamedBranch(t *testing.T) {
	r, origin := cherryRig(t)
	testkit.Git(t, r.main, "push", "-q", "origin", r.branch+":refs/heads/dev")
	testkit.Git(t, r.main, "push", "-q", "origin", r.branch+":refs/heads/merged")
	if code, out := horde(t, "done", r.task); code != 1 || !r.hasBranch() {
		t.Fatalf("without --into: %d branch %v\n%s", code, r.hasBranch(), out)
	}
	r.sessions()
	// the first run removed the session and tree; the retry still finds the branch by its task id
	code, out := horde(t, "done", "--into", "dev", r.task)
	if code != 0 || r.hasBranch() || !strings.Contains(out, "merge proven through origin/dev") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
	_ = origin
}

func TestDoneIntoUnusableOrOwnBranchIsRefused(t *testing.T) {
	for _, into := range []string{"a:b", "-x", "origin/", "", "feature/task/T1"} {
		r, _ := cherryRig(t)
		code, out := horde(t, "done", "--into", into, r.task)
		if code != 1 || !strings.Contains(out, "--into") {
			t.Errorf("%q: %d\n%s", into, code, out)
		}
		r.untouched(into, out)
	}
	if code, _ := horde(t, "done", "--into"); code != 64 {
		t.Errorf("flag without a value: %d", code)
	}
}

func TestDoneIntoWithoutOriginUsesTheLocalBranch(t *testing.T) {
	r := newDoneRig(t)
	testkit.Git(t, r.main, "branch", "dev", r.branch)
	code, out := horde(t, "done", "--into", "dev", r.task)
	if code != 0 || r.hasBranch() || !strings.Contains(out, "merge proven through dev") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneCherryKeepsWhatPatchIdsCannotProve(t *testing.T) {
	cases := map[string]func(t *testing.T, r *doneRig, origin string){
		"pick reverted later": func(t *testing.T, r *doneRig, origin string) {
			pick(t, r, origin, r.head)
			clone := filepath.Join(t.TempDir(), "c2")
			testkit.Git(t, r.main, "clone", "-q", origin, clone)
			testkit.Git(t, clone, "revert", "--no-edit", "HEAD")
			testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
		},
		"empty commit not picked": func(t *testing.T, r *doneRig, origin string) {
			pick(t, r, origin, r.head)
			testkit.Git(t, r.tree, "commit", "-q", "--allow-empty", "-m", "empty")
		},
		"squash of two commits": func(t *testing.T, r *doneRig, origin string) {
			testkit.Write(t, filepath.Join(r.tree, "c.txt"), "c\n")
			testkit.Git(t, r.tree, "add", "-A")
			testkit.Git(t, r.tree, "commit", "-q", "-m", "second")
			clone := filepath.Join(t.TempDir(), "c3")
			testkit.Git(t, r.main, "clone", "-q", origin, clone)
			testkit.Git(t, clone, "fetch", "-q", r.main, r.branch)
			testkit.Git(t, clone, "merge", "-q", "--squash", "FETCH_HEAD")
			testkit.Git(t, clone, "commit", "-q", "-m", "squash")
			testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
		},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			r, origin := cherryRig(t)
			set(t, r, origin)
			code, out := horde(t, "done", r.task)
			if code != 1 || !r.hasBranch() || !strings.Contains(out, "patch equivalence:") {
				t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
			}
			testkit.Git(t, r.main, "push", "-q", "origin", r.branch+":refs/heads/dev")
			r.sessions()
			code, out = horde(t, "done", "--into", "dev", r.task) // --into proves by ancestry only here, so this does delete
			if code != 0 || r.hasBranch() {
				t.Errorf("into dev: %d\n%s", code, out)
			}
		})
	}
}

func TestDoneIntoCannotNameTheTasksOtherBranchName(t *testing.T) {
	r, _ := cherryRig(t)
	testkit.Git(t, r.main, "branch", "task/T1", r.branch)
	code, out := horde(t, "done", "--into", "task/T1", r.task)
	if code != 1 || !strings.Contains(out, "own branch") {
		t.Errorf("%d\n%s", code, out)
	}
	r.untouched("task/T1", out)
}

func TestDoneBranchLookupIsExact(t *testing.T) {
	r, origin := cherryRig(t)
	pick(t, r, origin, r.head)
	testkit.Git(t, r.main, "branch", "task/T1/x", r.branch)
	horde(t, "done", r.task)
	r.sessions()
	code, out := horde(t, "done", r.task)
	if code != 0 || !strings.Contains(out, "already gone") || testkit.Git(t, r.main, "branch", "--list", "task/T1/x") == "" {
		t.Errorf("%d\n%s", code, out)
	}
}

// A rename a->b lists only b without --no-renames; main restoring a later must keep the branch.
func TestDoneCherryRenameRestoredLaterIsKept(t *testing.T) {
	r, origin := cherryRig(t)
	testkit.Git(t, r.tree, "mv", "a.txt", "z.txt")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "rename")
	pick(t, r, origin, r.head, testkit.Git(t, r.tree, "rev-parse", "HEAD"))
	clone := filepath.Join(t.TempDir(), "c4")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Write(t, filepath.Join(clone, "a.txt"), "back\n")
	testkit.Git(t, clone, "add", "-A")
	testkit.Git(t, clone, "commit", "-q", "-m", "restore a")
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || !strings.Contains(out, "files the branch changed differ") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneIntoIsIgnoredWhenAPullRequestProvesTheMerge(t *testing.T) {
	r, _ := cherryRig(t)
	r.shipped(7)
	code, out := horde(t, "done", "--into", "dev", r.task)
	if code != 0 || !strings.Contains(out, "--into dev is ignored: pull request pr:#7 proves the merge") {
		t.Errorf("%d\n%s", code, out)
	}
}

// A file named ":(nope)foo" is a pathspec magic prefix unless --literal-pathspecs is on; git then exits 128.
func TestDoneCherryFileNamedLikePathspecMagic(t *testing.T) {
	r, origin := cherryRig(t)
	testkit.Write(t, filepath.Join(r.tree, ":(nope)foo"), "x\n")
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "colon")
	pick(t, r, origin, r.head, testkit.Git(t, r.tree, "rev-parse", "HEAD"))
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasBranch() {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

// Only exit 1 of git diff --quiet means "differs"; any other failure is reported as itself, never as a difference.
func TestDoneCherryDiffFailureIsNotADifference(t *testing.T) {
	r, origin := cherryRig(t)
	pick(t, r, origin, r.head)
	gitPath, err := exec.LookPath("git") // the rig's logging wrapper, first on PATH
	if err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, gitPath, "#!/bin/sh\ncase \"$*\" in *\"diff --quiet\"*) echo boom >&2; exit 128 ;; esac\nexec \"$REAL_GIT\" \"$@\"\n")
	code, out := horde(t, "done", r.task)
	if code != 1 || !r.hasBranch() || !strings.Contains(out, "exit status 128") || strings.Contains(out, "files the branch changed differ") {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
}

func TestDoneIntoIgnoredLineNeverPrecedesAPullRequestRefusal(t *testing.T) {
	r, _ := cherryRig(t)
	r.shipped(7)
	t.Setenv("FAKE_STATE", "OPEN")
	code, out := horde(t, "done", "--into", "dev", r.task)
	if code != 1 || strings.Contains(out, "is ignored") {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestDoneIntoOriginSlashIsRefusedByItsGivenName(t *testing.T) {
	r, _ := cherryRig(t)
	if code, out := horde(t, "done", "--into", "origin/", r.task); code != 1 || !strings.Contains(out, `--into "origin/"`) {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestDoneBadStopCheckHeadKeepsBranchAndNeverReachesGit(t *testing.T) {
	r := newDoneRig(t)
	testkit.Git(t, r.main, "merge", "-q", r.branch) // merged, so the proof gets as far as the recorded head
	r.head = "--output=" + filepath.Join(t.TempDir(), "x")
	r.stopCheck("claude-1", r.tree)
	_, out := horde(t, "done", r.task)
	if !r.hasBranch() {
		t.Errorf("branch deleted:\n%s", out)
	}
	if strings.Contains(r.log(), "--output") {
		t.Errorf("git received the head:\n%s", r.log())
	}
}

func (r *doneRig) record() (rec ship.ShipRecord, ok bool) {
	data, err := os.ReadFile(filepath.Join(r.task, "ship.json"))
	if err != nil {
		return rec, false
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		r.t.Fatal(err)
	}
	return rec, true
}

func (r *doneRig) merge() {
	testkit.Git(r.t, r.main, "merge", "-q", "--no-ff", "-m", "merge", r.branch)
}

// A merge proven without a pull request is recorded, whatever the cleanup can still remove.
func TestDoneRecordsAProvenMerge(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*testing.T, *doneRig)
		code int
	}{
		"merged": {func(*testing.T, *doneRig) {}, 0},
		"everything already gone": {func(t *testing.T, r *doneRig) {
			testkit.Git(t, r.main, "worktree", "remove", r.tree)
			testkit.Git(t, r.main, "branch", "-q", "-d", r.branch)
			r.sessions()
		}, 0},
		"dirty tree":       {func(t *testing.T, r *doneRig) { testkit.Write(t, filepath.Join(r.tree, "new.txt"), "n\n") }, 1},
		"agent-deck fails": {func(t *testing.T, r *doneRig) { t.Setenv("FAKE_LIST_FAIL", "1") }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			r.merge()
			c.set(t, r)
			code, out := horde(t, "done", r.task)
			rec, ok := r.record()
			if code != c.code || !ok || !strings.Contains(out, "done: recorded as merged into main\n") {
				t.Fatalf("%d record %v\n%s", code, ok, out)
			}
			if !rec.OK || rec.PR != 0 || rec.Exit != 0 || rec.LastLine != "DONE" || rec.Command != "horde done" || rec.Proof != "main" ||
				rec.Head != r.head || rec.StartedAt == "" || rec.StartedAt != rec.FinishedAt {
				t.Errorf("%+v", rec)
			}
			wantMode(t, filepath.Join(r.task, "ship.json"), 0o600)
			_, listed := horde(t, "tasks", r.main)
			_, all := horde(t, "tasks", "--all", r.main)
			if c.code == 0 {
				if strings.Contains(listed, "T1") {
					t.Errorf("still listed: %s", listed)
				}
				if !strings.Contains(all, "shipped") || !strings.HasSuffix(all, "  main\n") {
					t.Errorf("%s", all)
				}
			} else {
				wantTail := "  main, cleanup pending: horde done " + r.task + "\n"
				if !strings.Contains(listed, "shipped") || !strings.HasSuffix(listed, wantTail) {
					t.Errorf("tasks: %q, want tail %q", listed, wantTail)
				}
				if all != listed {
					t.Errorf("tasks --all: %q, want %q", all, listed)
				}
			}
		})
	}
}

func TestDoneRecordsAgainstOriginAndByPatch(t *testing.T) {
	r, origin := cherryRig(t)
	pick(t, r, origin, r.head)
	code, out := horde(t, "done", r.task)
	if rec, _ := r.record(); code != 0 || rec.Proof != "origin/main (patch equivalence)" {
		t.Errorf("%d %+v\n%s", code, rec, out)
	}
	r, _ = cherryRig(t)
	r.merge()
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	code, out = horde(t, "done", r.task)
	if rec, _ := r.record(); code != 0 || rec.Proof != "origin/main" {
		t.Errorf("%d %+v\n%s", code, rec, out)
	}
}

func TestDoneNoRecord(t *testing.T) {
	const push = "done: no record: the merge is not in origin/main yet; push, then run horde done again; pull request: no merged pull request of feature/task/T1\n"
	r, _ := cherryRig(t)
	r.merge()
	_, out := horde(t, "done", r.task)
	if _, ok := r.record(); ok || !strings.Contains(out, push) {
		t.Errorf("unpushed: record %v\n%s", ok, out)
	}
	r, origin := cherryRig(t)
	r.merge()
	if err := os.RemoveAll(origin); err != nil {
		t.Fatal(err)
	}
	_, out = horde(t, "done", r.task)
	if _, ok := r.record(); ok || strings.Contains(out, push) || !strings.Contains(out, "done: no record: origin/main: git fetch origin main") {
		t.Errorf("origin unreachable: record %v\n%s", ok, out)
	}
	const noWork = "done: no record: the stop check holds no commit of this task\n"
	stop := func(r *doneRig, head string, dirty bool) {
		testkit.Write(t, filepath.Join(r.task, "stop-check.json"), fmt.Sprintf(`{"session":"claude-1","tree":%q,"head":%q,"dirty":%v}`, r.tree, head, dirty))
	}
	gone := func(r *doneRig) {
		testkit.Git(t, r.main, "worktree", "remove", r.tree)
		testkit.Git(t, r.main, "branch", "-q", "-D", r.branch)
		r.sessions()
	}
	later := func(r *doneRig) {
		testkit.Write(t, filepath.Join(r.tree, "c.txt"), "c\n")
		testkit.Git(t, r.tree, "add", "-A")
		testkit.Git(t, r.tree, "commit", "-q", "-m", "later")
	}
	for name, c := range map[string]struct {
		set  func(*doneRig)
		want string // the "no record" line's text; "" = none is printed
		into string
	}{
		"not merged":              {set: func(*doneRig) {}, want: "done: no record: main: "},
		"not merged, all gone":    {set: gone, want: "done: no record: main: "},
		"head is the Base commit": {set: func(r *doneRig) { stop(r, r.start, false) }, want: noWork},
		"dirty stop check":        {set: func(r *doneRig) { r.merge(); stop(r, r.head, true) }, want: noWork},
		"commits after the head":  {set: func(r *doneRig) { r.merge(); later(r) }, want: "done: no record: feature/task/T1 has commits after the accepted head\n"},
		"unreadable record":       {set: func(r *doneRig) { r.merge(); testkit.Write(t, filepath.Join(r.task, "stop-check.json"), "{") }, want: "done: no record: stop-check.json: "},
		"into is the task branch": {set: func(*doneRig) {}, want: "done: no record: feature/task/T1 is the task's own branch\n", into: "feature/task/T1"},
		"into is it, renamed": {set: func(r *doneRig) {
			testkit.Git(t, r.main, "branch", "renamed", r.head)
			gone(r)
		}, want: "done: no record: --into renamed is at the accepted head, so it proves nothing; main: ", into: "renamed"},
		"head git cannot resolve": {set: func(r *doneRig) { stop(r, strings.Repeat("1", 40), false) }, want: "is not proven to be in " + strings.Repeat("1", 40)},
		"closed":                  {set: func(r *doneRig) { r.merge(); testkit.Write(t, filepath.Join(r.task, "closed.json"), "{}") }},
		"subagent":                {set: func(r *doneRig) { r.merge(); r.brief("main", "subagent") }},
		"no stop check, fast-forwarded": {set: func(r *doneRig) { // a merged one is recorded: TestDoneWithoutStopCheckRecordsTheBranchTip
			testkit.Git(t, r.main, "merge", "-q", "--ff-only", r.branch)
			if err := os.Remove(filepath.Join(r.task, "stop-check.json")); err != nil {
				t.Fatal(err)
			}
		}, want: "done: no record: no stop check, and no agent-deck session names an executor tool other than claude"},
	} {
		r := newDoneRig(t)
		c.set(r)
		args := []string{"done", r.task}
		if c.into != "" {
			args = append(args, "--into", c.into)
		}
		_, out := horde(t, args...)
		said := strings.Contains(out, "done: no record")
		if _, ok := r.record(); ok || said != (c.want != "") || !strings.Contains(out, c.want) {
			t.Errorf("%s: record %v\n%s", name, ok, out)
		}
		if name == "not merged" && !r.hasBranch() {
			t.Errorf("%s: branch gone\n%s", name, out)
		}
	}
}

// A fetch that fails for the branch tip is reported as it is, not as unmerged commits.
func TestDoneTipFetchFailureIsNotAVerdict(t *testing.T) {
	r, _ := cherryRig(t)
	r.merge()
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	testkit.Write(t, filepath.Join(r.tree, "c.txt"), "c\n")
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "later")
	t.Setenv("FAKE_FETCH_ONCE", "1")
	_, out := horde(t, "done", r.task)
	line, _, _ := strings.Cut(out, "\n")
	if _, ok := r.record(); ok || !strings.HasPrefix(line, "done: no record: ") || !strings.Contains(line, "fetch broke") {
		t.Errorf("record %v\n%s", ok, out)
	}
}

func TestDoneBaseProofSurvivesAnUnfetchableInto(t *testing.T) {
	r, _ := cherryRig(t)
	r.merge()
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	_, out := horde(t, "done", "--into", "nosuch", r.task)
	if rec, ok := r.record(); !ok || rec.Proof != "origin/main" {
		t.Errorf("%v %+v\n%s", ok, rec, out)
	}
}

// Later commits that did reach the base do not block the record.
func TestDoneRecordsWhenTheTipIsMergedToo(t *testing.T) {
	r := newDoneRig(t)
	testkit.Write(t, filepath.Join(r.tree, "c.txt"), "c\n")
	testkit.Git(t, r.tree, "add", "-A")
	testkit.Git(t, r.tree, "commit", "-q", "-m", "later")
	r.merge()
	_, out := horde(t, "done", r.task)
	if rec, ok := r.record(); !ok || rec.Head != r.head {
		t.Errorf("%v %+v\n%s", ok, rec, out)
	}
}

func TestDoneLeavesAnExistingShipRecord(t *testing.T) {
	for _, old := range []string{`{"pr":7,"ok":true}`, `{"pr":0,"ok":false,"last_line":"x"}`, "not json"} {
		r := newDoneRig(t)
		r.merge()
		path := filepath.Join(r.task, "ship.json")
		testkit.Write(t, path, old)
		_, out := horde(t, "done", r.task)
		if got := testkit.Read(t, path); got != old || strings.Contains(out, "recorded") {
			t.Errorf("%s became %s\n%s", old, got, out)
		}
	}
}

func TestDoneAgainAfterTheRecordRemovesLeftovers(t *testing.T) {
	r := newDoneRig(t)
	r.merge()
	dirt := filepath.Join(r.tree, "new.txt")
	testkit.Write(t, dirt, "n\n")
	horde(t, "done", r.task)
	first := testkit.Read(t, filepath.Join(r.task, "ship.json"))
	if err := os.Remove(dirt); err != nil {
		t.Fatal(err)
	}
	code, out := horde(t, "done", r.task)
	if code != 0 || r.hasTree() || r.hasBranch() || testkit.Read(t, filepath.Join(r.task, "ship.json")) != first {
		t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
	}
}

func TestDoneRecordNotWrittenRemovesNothing(t *testing.T) {
	r := newDoneRig(t)
	r.merge()
	if err := os.Chmod(r.task, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r.task, 0o755) })
	code, out := horde(t, "done", r.task)
	if code != 1 || !strings.Contains(out, "done: record not written: ") || !r.hasTree() || !r.hasBranch() || lastOf(out) != "done: left everything: ship.json could not be written; nothing was removed" {
		t.Errorf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
	}
}

// movedRig: a task without a stop check on Base dev; origin's default branch main and origin's rel each hold a commit
// dev lacks.
func movedRig(t *testing.T) (*doneRig, string) {
	r, origin := cherryRig(t)
	r.hookless(r.toolSession("antigravity"))
	r.brief("dev", "session")
	testkit.Git(t, r.main, "push", "-q", "origin", "main:dev")
	moveMain(t, r, origin, "main.txt")
	clone := filepath.Join(t.TempDir(), "rel")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Git(t, clone, "checkout", "-q", "-b", "rel", "origin/dev")
	testkit.Write(t, filepath.Join(clone, "rel.txt"), "rel\n")
	testkit.Git(t, clone, "add", "-A")
	testkit.Git(t, clone, "commit", "-q", "-m", "rel")
	testkit.Git(t, clone, "push", "-q", "origin", "rel")
	testkit.Git(t, r.main, "fetch", "-q", "origin")
	return r, origin
}

// mergeOnOrigin merges the task branch into origin's branch with a merge commit.
func mergeOnOrigin(t *testing.T, r *doneRig, origin, branch string) {
	clone := filepath.Join(t.TempDir(), "merge")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Git(t, clone, "checkout", "-q", "-B", branch, "origin/"+branch)
	testkit.Git(t, clone, "fetch", "-q", r.main, r.branch)
	testkit.Git(t, clone, "merge", "-q", "--no-ff", "-m", "merge", "FETCH_HEAD")
	testkit.Git(t, clone, "push", "-q", "origin", branch)
}

// mergedAfterBase moves dev on, merges it into the task branch, and merges that into dev.
func mergedAfterBase(t *testing.T, r *doneRig, origin string) {
	testkit.Git(t, r.main, "push", "-q", "origin", "origin/rel:dev")
	testkit.Git(t, r.tree, "merge", "-q", "--no-ff", "-m", "merge dev", "origin/rel")
	mergeOnOrigin(t, r, origin, "dev")
}

// Without a stop check a commit any proving branch already held is not the task's work, whichever branch that is.
func TestDoneWithoutStopCheckTakesNoOtherBranchsCommitForWork(t *testing.T) {
	const noWork = "done: no record: the task branch holds no commit of its own after Base"
	reset := func(to string) func(*testing.T, *doneRig, string) {
		return func(t *testing.T, r *doneRig, _ string) { testkit.Git(t, r.tree, "reset", "-q", "--hard", to) }
	}
	for name, c := range map[string]struct {
		set   func(t *testing.T, r *doneRig, origin string)
		into  string
		proof string // "" = no record
		why   string
		stops bool // the branch that blocks the record stops the cleanup too
	}{
		"moved to the default branch": {reset("origin/main"), "", "", noWork, true},
		"moved to the --into branch":  {reset("origin/rel"), "rel", "", noWork, true},
		"only merged the default branch, then merged into Base": {func(t *testing.T, r *doneRig, origin string) {
			testkit.Git(t, r.tree, "reset", "-q", "--hard", r.start)
			testkit.Git(t, r.tree, "merge", "-q", "--no-ff", "-m", "merge main", "origin/main")
			mergeOnOrigin(t, r, origin, "dev")
		}, "", "", noWork, false},
		"merged into the default branch": {func(t *testing.T, r *doneRig, origin string) { mergeOnOrigin(t, r, origin, "main") }, "", "origin/main", "", false},
		"merged into the --into branch":  {func(t *testing.T, r *doneRig, origin string) { mergeOnOrigin(t, r, origin, "rel") }, "rel", "origin/rel", "", false},
		"not merged anywhere":            {func(*testing.T, *doneRig, string) {}, "rel", "", "done: no record: ", false},
		"merged into Base, which went on into the default branch": {func(t *testing.T, r *doneRig, origin string) {
			mergeOnOrigin(t, r, origin, "dev")
			clone := filepath.Join(t.TempDir(), "promote")
			testkit.Git(t, r.main, "clone", "-q", origin, clone)
			testkit.Git(t, clone, "merge", "-q", "--no-ff", "-m", "promote", "origin/dev")
			testkit.Git(t, clone, "push", "-q", "origin", "main")
		}, "", "origin/dev", "", false},
		"the default branch cannot be read": {func(t *testing.T, r *doneRig, origin string) {
			mergeOnOrigin(t, r, origin, "dev")
			t.Setenv("FAKE_LS_REMOTE_FAIL", "1")
		}, "", "", "ls-remote broke", true},
		// dev's merge of main looks like a merge of the task, only main's own line tells
		"moved to the default branch, which then went into Base": {func(t *testing.T, r *doneRig, origin string) {
			testkit.Git(t, r.tree, "reset", "-q", "--hard", "origin/main")
			mergeOnOrigin(t, r, origin, "dev")
		}, "", "", noWork, true},
		// the same graph as the case above, so refused too: the named limit in branchHead
		"merged into Base, the --into branch fast-forwarded to it": {func(t *testing.T, r *doneRig, origin string) {
			testkit.Git(t, r.tree, "push", "-q", "origin", "HEAD:refs/heads/ff")
			mergeOnOrigin(t, r, origin, "dev")
		}, "ff", "", noWork, true},
		"the --into branch cannot be read": {func(t *testing.T, r *doneRig, origin string) {
			mergeOnOrigin(t, r, origin, "dev")
		}, "nosuch", "", "a run without --into may prove the merge by Base", true},
		"empty while Base moved on, with --into": {func(t *testing.T, r *doneRig, _ string) {
			testkit.Git(t, r.tree, "reset", "-q", "--hard", r.start)
			testkit.Git(t, r.main, "push", "-q", "origin", "origin/rel:dev")
		}, "rel", "", noWork, false},
		// the task's one own commit, then a merge of Base: only the branch fast-forwarded to that commit held it
		"merged into Base, the --into branch at an earlier commit": {func(t *testing.T, r *doneRig, origin string) {
			testkit.Git(t, r.tree, "push", "-q", "origin", "HEAD:refs/heads/ff")
			mergedAfterBase(t, r, origin)
		}, "ff", "", noWork, true},
		"merged into Base, the default branch at an earlier commit": {func(t *testing.T, r *doneRig, origin string) {
			testkit.Git(t, r.tree, "push", "-q", "-f", "origin", "HEAD:refs/heads/main")
			mergedAfterBase(t, r, origin)
		}, "", "", noWork, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, origin := movedRig(t)
			c.set(t, r, origin)
			args := []string{"done", r.task}
			if c.into != "" {
				args = []string{"done", "--into", c.into, r.task}
			}
			code, out := horde(t, args...)
			rec, ok := r.record()
			if c.proof != "" {
				if code != 0 || !ok || rec.Proof != c.proof || r.hasBranch() {
					t.Errorf("%d record %v %+v branch %v\n%s", code, ok, rec, r.hasBranch(), out)
				}
				return
			}
			if code != 1 || ok || !r.hasBranch() || !strings.Contains(out, c.why) {
				t.Errorf("%d record %v branch %v\n%s", code, ok, r.hasBranch(), out)
			}
			if stopped := strings.HasPrefix(lastOf(out), "done: left everything: ") && strings.Contains(lastOf(out), strings.TrimPrefix(c.why, "done: no record: ")); stopped != c.stops || r.hasTree() != c.stops {
				t.Errorf("stopped %v tree %v, want %v\n%s", stopped, r.hasTree(), c.stops, out)
			}
		})
	}
	// horde watch asks before it runs done
	t.Run("BranchHead", func(t *testing.T) {
		r, _ := movedRig(t)
		testkit.Git(t, r.tree, "reset", "-q", "--hard", "origin/main")
		if tip, err := ship.BranchHead(r.task); !errors.Is(err, ship.ErrNoOwnWork) {
			t.Errorf("%q %v", tip, err)
		}
	})
}

// The session row alone names the executor's tool here, so a run that a proving branch blocks removes nothing, and the
// next run can still record the task.
func TestDoneWithoutStopCheckBlockedByABranchCanRunAgain(t *testing.T) {
	for name, c := range map[string]struct {
		into         string
		lsRemoteFail string
		mergeBase    bool // the task merged Base after its own commit
	}{
		"--into cannot be read":            {into: "nosuch"},
		"--into fast-forwarded to the tip": {into: "ff"},
		"--into at an earlier commit":      {into: "ff", mergeBase: true},
		"default branch cannot be read":    {lsRemoteFail: "1"},
	} {
		t.Run(name, func(t *testing.T) {
			r, origin := movedRig(t)
			if err := os.Remove(filepath.Join(r.task, "launch.json")); err != nil {
				t.Fatal(err)
			}
			testkit.Git(t, r.tree, "push", "-q", "origin", "HEAD:refs/heads/ff")
			if c.mergeBase {
				mergedAfterBase(t, r, origin)
			} else {
				mergeOnOrigin(t, r, origin, "dev")
			}
			t.Setenv("FAKE_LS_REMOTE_FAIL", c.lsRemoteFail)
			args := []string{"done", r.task}
			if c.into != "" {
				args = append(args, "--into", c.into)
			}
			code, out := horde(t, args...)
			if _, ok := r.record(); code != 1 || ok || !strings.HasPrefix(lastOf(out), "done: left everything: ") {
				t.Fatalf("%d record %v\n%s", code, ok, out)
			}
			r.untouched(name, out)
			t.Setenv("FAKE_LS_REMOTE_FAIL", "")
			code, out = horde(t, "done", r.task)
			if rec, ok := r.record(); code != 0 || !ok || rec.Proof != "origin/dev" || r.hasBranch() || r.hasTree() || lastOf(out) != "done: ok" {
				t.Errorf("again: %d record %v %+v branch %v tree %v\n%s", code, ok, rec, r.hasBranch(), r.hasTree(), out)
			}
		})
	}
}
