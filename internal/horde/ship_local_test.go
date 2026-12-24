package horde

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// shipLocal accepts the rig's task, sets the profile's Ship command to command and runs the one-argument ship.
func (r *doneRig) shipLocal(command string, args ...string) (int, string) {
	r.t.Helper()
	// horde's own git merge commits: an identity of the test's, never the machine's (CI has none)
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_COMMITTER_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_EMAIL": "t@example.invalid"} {
		r.t.Setenv(k, v)
	}
	writeReport(r.t, r.task, goodReport())
	testkit.Write(r.t, filepath.Join(r.task, "stop-check.json"), `{"ok":true,"report_sha256":"`+report.FileSum(filepath.Join(r.task, "report.json"))+
		`","session":"claude-1","tree":"`+r.tree+`","head":"`+r.head+`","dirty":`+strconv.FormatBool(r.dirtyClaim)+`}`)
	testkit.Write(r.t, filepath.Join(r.main, ".horde", "profile.md"), shipLabel+command+"\n")
	if len(args) == 0 {
		args = []string{r.task}
	}
	return horde(r.t, append([]string{"ship"}, args...)...)
}

// mainCommit commits files on main in the main checkout and returns the new head.
func (r *doneRig) mainCommit(files map[string]string) string {
	return commitFiles(r.t, r.main, files, "on main")
}

// unchanged: main is at want, no merge is in progress, the tracked tree is clean and the task is left as it was.
func (r *doneRig) unchanged(name, want, out string) {
	r.t.Helper()
	if got := testkit.Git(r.t, r.main, "rev-parse", "HEAD"); got != want {
		r.t.Errorf("%s: main moved to %s from %s:\n%s", name, got, want, out)
	}
	if exists(filepath.Join(r.main, ".git", "MERGE_HEAD")) {
		r.t.Errorf("%s: a merge is left in progress", name)
	}
	if st := testkit.Git(r.t, r.main, "status", "--porcelain", "--untracked-files=no"); st != "" {
		r.t.Errorf("%s: main is dirty: %s", name, st)
	}
	if exists(filepath.Join(r.task, "ship.json")) {
		r.t.Errorf("%s: ship.json written", name)
	}
	r.untouched(name, out)
}

func (r *doneRig) shippedByMerge(out string) {
	r.t.Helper()
	if !strings.Contains(out, "merged "+r.head[:12]+" into main\n") || lastOf(out) != "DONE" || strings.Count(out, "DONE") != 1 {
		r.t.Errorf("%s", out)
	}
	if r.hasTree() || r.hasBranch() {
		r.t.Errorf("tree %v branch %v:\n%s", r.hasTree(), r.hasBranch(), out)
	}
	m := readShip(r.t, filepath.Join(r.task, "ship.json"))
	if m["ok"] != true || m["pr"] != float64(0) || m["command"] != "merge" || m["head"] != testkit.Git(r.t, r.main, "rev-parse", "HEAD") {
		r.t.Errorf("ship.json: %v", m)
	}
	if log := r.log(); strings.Contains(log, "fetch") || strings.Contains(log, "push") || strings.Contains(log, "gh ") {
		r.t.Errorf("went to a remote:\n%s", log)
	}
	if code, tasks := horde(r.t, "tasks", "--all", r.main); code != 0 || !strings.Contains(tasks, "shipped") {
		r.t.Errorf("horde tasks: %d %s", code, tasks)
	}
}

func TestShipMergeFastForwards(t *testing.T) {
	r := newDoneRig(t)
	code, out := r.shipLocal("merge")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Git(t, r.main, "rev-parse", "HEAD"); got != r.head {
		t.Errorf("main at %s, want the tip %s", got, r.head)
	}
	r.shippedByMerge(out)
}

// main moved after the task was cut: a merge commit, the case a hand fast-forward failed on (2026-12-09).
func TestShipMergeDivergedBaseMakesAMergeCommit(t *testing.T) {
	r := newDoneRig(t)
	before := r.mainCommit(map[string]string{"c.txt": "c\n"})
	code, out := r.shipLocal("merge")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if p1, p2 := testkit.Git(t, r.main, "rev-parse", "HEAD^1"), testkit.Git(t, r.main, "rev-parse", "HEAD^2"); p1 != before || p2 != r.head {
		t.Errorf("parents %s %s, want %s %s", p1, p2, before, r.head)
	}
	if testkit.Read(t, filepath.Join(r.main, "b.txt")) != "b\n" || testkit.Read(t, filepath.Join(r.main, "c.txt")) != "c\n" {
		t.Error("the merge lost a side")
	}
	r.shippedByMerge(out)
}

func TestShipMergeFailuresLeaveMainUnchanged(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(r *doneRig)
		want  string
	}{
		"conflict": {func(r *doneRig) { r.mainCommit(map[string]string{"b.txt": "other\n"}) }, "b.txt"},
		"commit-msg hook": {func(r *doneRig) {
			r.mainCommit(map[string]string{"c.txt": "c\n"})
			hooks := t.TempDir()
			testkit.Executable(t, filepath.Join(hooks, "commit-msg"), "#!/bin/sh\necho 'hook says no' >&2\nexit 1\n")
			testkit.Git(t, r.main, "config", "core.hooksPath", hooks)
		}, "hook says no"},
		"untracked file in the way": {func(r *doneRig) { testkit.Write(t, filepath.Join(r.main, "b.txt"), "mine\n") }, "untracked"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			c.setup(r)
			before := testkit.Git(t, r.main, "rev-parse", "HEAD")
			code, out := r.shipLocal("merge")
			if code != 1 || !strings.Contains(out, c.want) || strings.Contains(out, "DONE") {
				t.Errorf("%d %s", code, out)
			}
			r.unchanged(name, before, out)
			if name == "untracked file in the way" && testkit.Read(t, filepath.Join(r.main, "b.txt")) != "mine\n" {
				t.Error("the untracked file was overwritten")
			}
		})
	}
}

func TestShipMergeRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(r *doneRig)
		want  string
	}{
		"dirty main":     {func(r *doneRig) { testkit.Write(t, filepath.Join(r.main, "a.txt"), "changed\n") }, "uncommitted changes"},
		"other branch":   {func(r *doneRig) { testkit.Git(t, r.main, "switch", "-q", "-c", "other") }, "has other checked out, not the brief's Base main"},
		"dirty executor": {func(r *doneRig) { testkit.Write(t, filepath.Join(r.tree, "late.txt"), "x\n") }, "uncommitted"},
		"moved tip":      {func(r *doneRig) { commitFiles(t, r.tree, map[string]string{"late.txt": "x\n"}, "late") }, "claim completion again"},
		"origin remote":  {func(r *doneRig) { testkit.Git(t, r.main, "remote", "add", "origin", t.TempDir()) }, "without an origin remote"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			c.setup(r)
			before := testkit.Git(t, r.main, "rev-parse", "HEAD")
			code, out := r.shipLocal("merge")
			if code != 1 || !strings.Contains(out, c.want) {
				t.Errorf("%d %s", code, out)
			}
			if strings.Contains(r.log(), "git merge") {
				t.Errorf("merge ran:\n%s", r.log())
			}
			if got := testkit.Git(t, r.main, "rev-parse", "HEAD"); got != before || exists(filepath.Join(r.task, "ship.json")) {
				t.Errorf("main at %s, want %s, or ship.json written", got, before)
			}
			r.untouched(name, out)
		})
	}
}

// A stop check without a committed head (dirty or no head) cannot be merged: what would ship is unknown.
func TestShipMergeRefusesAnUncommittedStopCheck(t *testing.T) {
	for _, fields := range []string{`"dirty": true`, `"head": ""`} {
		r := newDoneRig(t)
		writeReport(t, r.task, goodReport())
		before := testkit.Git(t, r.main, "rev-parse", "HEAD")
		testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), shipLabel+"merge\n")
		stopCheckWith(t, r.task, `"session": "claude-1", "tree": "`+r.tree+`", "head": "`+r.head+`", `+fields)
		if fields == `"head": ""` {
			stopCheckWith(t, r.task, `"session": "claude-1", "tree": "`+r.tree+`", "dirty": false`)
		}
		code, out := horde(t, "ship", r.task)
		if code != 1 || !strings.Contains(out, "claim completion again") {
			t.Errorf("%s: %d %s", fields, code, out)
		}
		r.unchanged(fields, before, out)
	}
}

// Ship command merge runs no script that could read the lead checks' records: horde ship itself refuses without a pass.
func TestShipMergeNeedsTheLeadChecks(t *testing.T) {
	r := newDoneRig(t)
	before := testkit.Git(t, r.main, "rev-parse", "HEAD")
	const command = "merge\nLead checks before ship: smoke"
	for _, c := range [][2]string{{"", "no result recorded"}, {"fail", "its record says \"fail\""}, {"pass", ""}} {
		if c[0] != "" {
			if err := os.MkdirAll(filepath.Join(r.task, "preship"), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(r.task, "preship", "smoke.json"), `{"check":"smoke","result":"`+c[0]+`","head":"`+r.head+`"}`)
		}
		code, out := r.shipLocal(command)
		if c[0] == "pass" {
			if code != 0 {
				t.Errorf("%d %s", code, out)
			}
			r.shippedByMerge(out)
			continue
		}
		if code != 1 || !strings.Contains(out, c[1]) || !strings.Contains(out, "horde gate --record smoke "+r.task+" pass|fail") {
			t.Errorf("%q: %d %s", c[0], code, out)
		}
		r.unchanged(c[0], before, out)
	}
}

func TestShipMergePRFormRefuses(t *testing.T) {
	r := newDoneRig(t)
	before := testkit.Git(t, r.main, "rev-parse", "HEAD")
	code, out := r.shipLocal("merge", r.task, "7")
	if code != 1 || !strings.HasSuffix(out, "Ship command: merge ships a task without a pull request: run horde ship "+r.task+"\n") || strings.Contains(r.log(), "gh ") {
		t.Errorf("%d %s", code, out)
	}
	r.unchanged("pr form", before, out)
}

// A repository that shipped with merge and then got a remote: every refusal names the profile line and the way out,
// once, after its own text.
func TestShipMergeWithOriginNamesTheProfileLine(t *testing.T) {
	const hint = "; the profile's `Ship command: merge` is for a repository without a remote: set it with `horde profile set \"Ship command\" none` (the project ships by its own procedure), or propose `pr-merge` there (horde merges the pull request itself; the owner is asked)\n"
	for name, c := range map[string]struct {
		args func(r *doneRig) []string
		own  func(r *doneRig) string
	}{
		"one argument": {
			func(r *doneRig) []string { return []string{r.task} },
			func(r *doneRig) string { return "has one; ship through a pull request" },
		},
		"pr form": {
			func(r *doneRig) []string { return []string{r.task, "7"} },
			func(r *doneRig) string { return "run horde ship " + r.task },
		},
		"integration": {
			func(r *doneRig) []string {
				review := filepath.Join(r.t.TempDir(), "review.md")
				testkit.Write(r.t, review, "No findings.\n")
				return []string{"--tasks", r.task, "7", "--review", review, "--head", r.head}
			},
			func(r *doneRig) string { return "run horde ship <task dir>" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoneRig(t)
			testkit.Git(t, r.main, "remote", "add", "origin", t.TempDir())
			before := testkit.Git(t, r.main, "rev-parse", "HEAD")
			code, out := r.shipLocal("merge", c.args(r)...)
			if code != 1 || !strings.HasSuffix(out, c.own(r)+hint) || strings.Count(out, "horde profile set") != 1 {
				t.Errorf("%d %s", code, out)
			}
			r.unchanged(name, before, out)
		})
	}
}

func TestShipOneArgumentWithoutShipCommandIsUnchanged(t *testing.T) {
	r := newDoneRig(t)
	before := testkit.Git(t, r.main, "rev-parse", "HEAD")
	code, out := r.shipLocal("none")
	if code != 1 || !strings.Contains(out, "this project has no ship command") {
		t.Errorf("%d %s", code, out)
	}
	r.unchanged("none", before, out)
}

// A merge the owner staged before the ship (a clean tree, MERGE_HEAD present) is refused and left as it was.
func TestShipMergeRefusesAMergeInProgress(t *testing.T) {
	r := newDoneRig(t)
	before := r.mainCommit(map[string]string{"c.txt": "c\n"})
	testkit.Git(t, r.main, "merge", "-q", "-s", "ours", "--no-ff", "--no-commit", r.branch)
	code, out := r.shipLocal("merge")
	if code != 1 || !strings.Contains(out, "a merge is in progress in "+r.main+"; conclude or abort it first") {
		t.Errorf("%d %s", code, out)
	}
	if !exists(filepath.Join(r.main, ".git", "MERGE_HEAD")) || testkit.Git(t, r.main, "rev-parse", "HEAD") != before || exists(filepath.Join(r.task, "ship.json")) {
		t.Error("the staged merge was touched or something shipped")
	}
	if log := r.log(); strings.Contains(log, "merge --abort") || strings.Contains(log, "merge --ff") {
		t.Errorf("ran a merge:\n%s", log)
	}
	r.untouched("merge in progress", out)
}

// The executor's worktree is already gone (removed by hand after acceptance): nothing to check there, the merge goes on.
func TestShipMergeWithTheExecutorTreeGone(t *testing.T) {
	r := newDoneRig(t)
	testkit.Git(t, r.main, "worktree", "remove", r.tree)
	r.sessions()
	code, out := r.shipLocal("merge")
	if code != 0 || testkit.Git(t, r.main, "rev-parse", "HEAD") != r.head {
		t.Fatalf("%d %s", code, out)
	}
	r.shippedByMerge(out)
}

func TestShipMergeKeepSkipsTheCleanup(t *testing.T) {
	r := newDoneRig(t)
	code, out := r.shipLocal("merge", "--keep", r.task)
	if code != 0 || lastOf(out) != "DONE" || !strings.Contains(out, "cleanup skipped (--keep)") || !r.hasTree() || !r.hasBranch() {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := horde(t, "done", r.task); code != 0 || r.hasBranch() {
		t.Errorf("%d %s", code, out)
	}
}
