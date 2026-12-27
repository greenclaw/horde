package watch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// doneWatchRig: a Ship command none repository with origin on "GitHub" (a bare repository through insteadOf), a fake gh,
// and task T1 whose two commits are pushed on its branch, claimed and reported; lead-1 (my-lead) and the executor are
// listed. It returns the task dir and the task branch's tip.
func doneWatchRig(t *testing.T) (r *deckRig, taskDir, tree, tip, origin string) {
	t.Helper()
	r = newDeckRig(t)
	testkit.Write(t, filepath.Join(r.main, ".git", "info", "exclude"), ".horde/\n")
	start := testkit.Git(t, r.main, "rev-parse", "HEAD")
	origin = filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.main, "init", "-q", "--bare", origin)
	testkit.Git(t, r.main, "remote", "add", "origin", origin)
	testkit.Git(t, r.main, "push", "-q", "origin", "main")
	testkit.Git(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	testkit.Git(t, r.main, "remote", "set-url", "origin", "git@github.com:o/r.git")
	testkit.Git(t, r.main, "config", "url."+origin+".insteadOf", "git@github.com:o/r.git")
	if err := os.MkdirAll(filepath.Join(r.main, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"),
		"# Profile\nShip command (the lead runs it through `horde ship`; `{pr}` is the pull request number): none <!-- the lead merges -->\n")

	tree = r.taskTree("feature/task/T1", "T1")
	for _, f := range []string{"a.txt", "b.txt"} { // two commits: a squash of them is no patch equivalence, only the PR proves it
		testkit.Write(t, filepath.Join(tree, f), f+"\n")
		testkit.Git(t, tree, "add", "-A")
		testkit.Git(t, tree, "commit", "-q", "-m", f)
	}
	tip = testkit.Git(t, tree, "rev-parse", "HEAD")
	testkit.Git(t, r.main, "push", "-q", "origin", "feature/task/T1")
	taskDir = filepath.Join(r.main, ".horde", "tasks", "T1")
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), fmt.Sprintf(
		"# Task T1: test\nTicket: none - test     Lead session: my-lead     Base: main @ %s\n\n## Run config\nMode: session\n", start))
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), fmt.Sprintf(
		`{"ok":true,"session":"claude-1","tree":%q,"head":%q,"checked_at":%q}`, tree, tip, time.Now().Format(time.RFC3339Nano)))
	testkit.Executable(t, filepath.Join(r.bin, "gh"), `#!/bin/sh
echo "gh $*" >> "$FAKE/gh.log"
case "$1 $2" in
"issue list") echo "[]" ;;
"pr list") cat "$FAKE/prs.json" 2>/dev/null || echo "[]" ;;
*) echo '{"state":"MERGED"}' ;;
esac
`)
	r.registerRepos(r.main)
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: "idle", tool: "claude", claude: "claude-1"},
	)
	if out := r.tick(); r.doneGhCalls() != 0 || r.sends() != 0 { // the repository's first tick seeds it and closes nothing
		t.Fatalf("seeding tick: gh %d, sends %d:\n%s", r.doneGhCalls(), r.sends(), out)
	}
	return r, taskDir, tree, tip, origin
}

// squashMerge puts the task branch squashed onto origin's main as pull request 7, whose head is the branch tip.
func squashMerge(t *testing.T, r *deckRig, origin, tip string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "squash")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Git(t, clone, "push", "-q", "origin", tip+":refs/pull/7/head")
	testkit.Git(t, clone, "merge", "-q", "--squash", "origin/feature/task/T1")
	testkit.Git(t, clone, "commit", "-q", "-m", "squash (#7)")
	testkit.Git(t, clone, "push", "-q", "origin", "main")
	testkit.Write(t, filepath.Join(r.fake, "prs.json"), fmt.Sprintf(
		`[{"number":7,"headRefOid":%q,"baseRefName":"main","mergedAt":"2026-12-17T10:00:00Z","headRepositoryOwner":{"login":"o"}}]`, tip))
}

func (r *deckRig) doneGhCalls() int {
	b, _ := os.ReadFile(filepath.Join(r.fake, "gh.log"))
	return strings.Count(string(b), "gh pr ")
}

func (r *deckRig) deckLog() string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	return string(b)
}

func hasBranch(t *testing.T, main string) bool {
	return testkit.Git(t, main, "branch", "--list", "feature/task/T1") != ""
}

func TestWatchClosesASquashMergedTaskOfAShipCommandNoneRepository(t *testing.T) {
	r, taskDir, tree, tip, origin := doneWatchRig(t)
	squashMerge(t, r, origin, tip)
	out := r.tick()
	if !repoFileExists(filepath.Join(taskDir, "ship.json")) {
		t.Fatalf("no ship.json:\n%s\ngh: %d", out, r.doneGhCalls())
	}
	if hasBranch(t, r.main) {
		t.Errorf("task branch kept:\n%s", out)
	}
	if _, err := os.Stat(tree); err == nil {
		t.Errorf("worktree kept:\n%s", out)
	}
	if log := r.deckLog(); !strings.Contains(log, "remove exec-1") {
		t.Errorf("executor session not removed:\n%s", log)
	}
	msg := r.sent("lead-1")
	if r.sends() != 1 || !strings.Contains(msg, "T1: merged into pull request pr:#7; horde watch ran horde done: session, worktree and branch removed") {
		t.Fatalf("sends=%d message:\n%s\ntick:\n%s", r.sends(), msg, out)
	}
	r.tick()
	out = r.tick()
	if r.sends() != 1 {
		t.Fatalf("a later tick sent again (%d sends):\n%s", r.sends(), out)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.home, "watch.json"))), &st); err != nil {
		t.Fatal(err)
	}
	if st["done_notices"] != nil || st["done_tried"] != nil {
		t.Errorf("state kept the closed task: %v", st)
	}
}

func TestWatchLeavesAnUnmergedTaskAloneAndWaits30Minutes(t *testing.T) {
	r, taskDir, tree, _, _ := doneWatchRig(t)
	out := r.tick()
	if repoFileExists(filepath.Join(taskDir, "ship.json")) {
		t.Fatalf("ship.json written for an unmerged task:\n%s", out)
	}
	if r.sends() != 0 {
		t.Fatalf("a notice was sent:\n%s", r.sent("lead-1"))
	}
	if !hasBranch(t, r.main) {
		t.Errorf("branch removed:\n%s", out)
	}
	if _, err := os.Stat(tree); err != nil {
		t.Errorf("worktree removed:\n%s", out)
	}
	if log := r.deckLog(); strings.Contains(log, "session stop") || strings.Contains(log, "remove exec-1") {
		t.Errorf("session touched:\n%s", log)
	}
	calls := r.doneGhCalls()
	if calls == 0 {
		t.Fatalf("the merge proof never asked gh:\n%s", out)
	}
	r.tick()
	if r.doneGhCalls() != calls {
		t.Fatalf("a tick within 30 minutes ran gh again: %d then %d", calls, r.doneGhCalls())
	}
	// 31 minutes later it is tried again
	path := filepath.Join(r.home, "watch.json")
	var st map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, path)), &st); err != nil {
		t.Fatal(err)
	}
	tried, _ := st["done_tried"].(map[string]any)
	if len(tried) != 1 {
		t.Fatalf("done_tried: %v", st["done_tried"])
	}
	for k := range tried {
		tried[k] = time.Now().Add(-31 * time.Minute).Format(time.RFC3339Nano)
	}
	b, _ := json.Marshal(st)
	testkit.Write(t, path, string(b))
	r.tick()
	if r.doneGhCalls() == calls || r.sends() != 0 || !hasBranch(t, r.main) {
		t.Fatalf("after 30 minutes: gh %d (was %d), sends %d, branch %v", r.doneGhCalls(), calls, r.sends(), hasBranch(t, r.main))
	}
}

func TestWatchLeavesTasksOfOtherShipCommandsAlone(t *testing.T) {
	for _, value := range []string{"TODO, or \"none\"", "", "merge", "make ship {pr}"} {
		r, taskDir, _, tip, origin := doneWatchRig(t)
		squashMerge(t, r, origin, tip)
		testkit.Write(t, filepath.Join(r.main, ".horde", "profile.md"), "Ship command (note): "+value+"\n")
		out := r.tick()
		if repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 || !hasBranch(t, r.main) {
			t.Errorf("Ship command %q: ship.json or gh or cleanup:\n%s", value, out)
		}
	}
}

// A proven merge with a dirty tree: ship.json is written, the cleanup refuses and keeps everything, one notice says so.
func TestWatchProvenButLeftTellsTheLeadOnce(t *testing.T) {
	r, taskDir, tree, tip, origin := doneWatchRig(t)
	squashMerge(t, r, origin, tip)
	testkit.Write(t, filepath.Join(tree, "late.txt"), "late\n")
	out := r.tick()
	if !repoFileExists(filepath.Join(taskDir, "ship.json")) || !hasBranch(t, r.main) {
		t.Fatalf("ship.json %v branch %v:\n%s", repoFileExists(filepath.Join(taskDir, "ship.json")), hasBranch(t, r.main), out)
	}
	msg := r.sent("lead-1")
	if r.sends() != 1 || !strings.Contains(msg, "T1: merged into pull request pr:#7; horde watch ran horde done, which left everything:") ||
		!strings.Contains(msg, "finish it: horde done ") {
		t.Fatalf("sends=%d message:\n%s", r.sends(), msg)
	}
	r.tick()
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("sent again: %d", r.sends())
	}
}

func TestWatchMissingProfileIsSkippedQuietly(t *testing.T) {
	r, taskDir, _, tip, origin := doneWatchRig(t)
	squashMerge(t, r, origin, tip)
	if err := os.Remove(filepath.Join(r.main, ".horde", "profile.md")); err != nil {
		t.Fatal(err)
	}
	out := r.tick()
	if strings.Contains(out, "profile") || repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 {
		t.Fatalf("missing profile warned or closed:\n%s", out)
	}
}

func TestWatchRecordNotWrittenWarns(t *testing.T) {
	r, taskDir, _, tip, origin := doneWatchRig(t)
	squashMerge(t, r, origin, tip)
	if err := os.Chmod(taskDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(taskDir, 0o755)
	out := r.tick()
	if !strings.Contains(out, "T1: merge proven but ship.json not written, tried again in 30m0s") || !hasBranch(t, r.main) || r.sends() != 0 {
		t.Fatalf("no warn, or cleaned up without a record:\n%s", out)
	}
}

func TestWatchUndeliveredDoneNoticeIsDroppedAfter24h(t *testing.T) {
	r, _, _, tip, origin := doneWatchRig(t)
	squashMerge(t, r, origin, tip)
	r.sessionsFull() // no lead, no session at all
	r.tick()
	path := filepath.Join(r.home, "watch.json")
	var st map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, path)), &st); err != nil {
		t.Fatal(err)
	}
	notices, _ := st["done_notices"].(map[string]any)
	if len(notices) != 1 {
		t.Fatalf("done_notices: %v", st["done_notices"])
	}
	for _, n := range notices {
		n.(map[string]any)["at"] = time.Now().Add(-25 * time.Hour).Format(time.RFC3339Nano)
	}
	b, _ := json.Marshal(st)
	testkit.Write(t, path, string(b))
	out := r.tick()
	if !strings.Contains(out, "T1: closed-task notice not delivered within 24h0m0s, dropped") || strings.Contains(testkit.Read(t, path), "done_notices") {
		t.Fatalf("notice not dropped:\n%s", out)
	}
}

// A failed agent-deck read on the tick after the notice was queued keeps its offer: the notice is not sent twice.
func TestWatchDoneNoticeSurvivesADeckReadFailure(t *testing.T) {
	r, _, _, tip, origin := doneWatchRig(t)
	squashMerge(t, r, origin, tip)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("sends=%d", r.sends())
	}
	all := testkit.Read(t, filepath.Join(r.fake, "all.json"))
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	r.tick()
	testkit.Write(t, filepath.Join(r.fake, "all.json"), all)
	out := r.tick()
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("the notice was sent again after a deck failure: %d sends\n%s", r.sends(), out)
	}
}

// agyRig turns doneWatchRig's task into one run by an executor without Claude hooks: no stop check, a report, its
// Antigravity session stopped.
func agyRig(t *testing.T) (r *deckRig, taskDir, tree, tip, origin string) {
	t.Helper()
	r, taskDir, tree, tip, origin = doneWatchRig(t)
	if err := os.Remove(filepath.Join(taskDir, "stop-check.json")); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "report.json"), "{}\n")
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: "stopped", tool: "antigravity"},
	)
	return r, taskDir, tree, tip, origin
}

// mergeCommit merges the task branch into origin's main with a merge commit, as a pull request's merge button does.
func mergeCommit(t *testing.T, r *deckRig, origin string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "merge")
	testkit.Git(t, r.main, "clone", "-q", origin, clone)
	testkit.Write(t, filepath.Join(clone, "other.txt"), "o\n") // main moved on meanwhile
	testkit.Git(t, clone, "add", "-A")
	testkit.Git(t, clone, "commit", "-q", "-m", "other")
	testkit.Git(t, clone, "merge", "-q", "--no-ff", "-m", "merge T1", "origin/feature/task/T1")
	testkit.Git(t, clone, "push", "-q", "origin", "main")
}

// ageState moves the unproven clock back by unproven and the last try back by 31 minutes.
func ageState(t *testing.T, r *deckRig, unproven time.Duration) {
	t.Helper()
	path := filepath.Join(r.home, "watch.json")
	var st map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, path)), &st); err != nil {
		t.Fatal(err)
	}
	for k := range st["done_tried"].(map[string]any) {
		st["done_tried"].(map[string]any)[k] = time.Now().Add(-31 * time.Minute).Format(time.RFC3339Nano)
	}
	if u, ok := st["done_unproven"].(map[string]any); ok && unproven > 0 {
		for _, v := range u {
			v.(map[string]any)["since"] = time.Now().Add(-unproven).Format(time.RFC3339Nano)
		}
	}
	b, _ := json.Marshal(st)
	testkit.Write(t, path, string(b))
}

func TestWatchClosesAMergedTaskWithoutAStopCheck(t *testing.T) {
	r, taskDir, tree, tip, origin := agyRig(t)
	mergeCommit(t, r, origin)
	out := r.tick()
	var rec struct{ Head string }
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "ship.json"))), &rec); err != nil || rec.Head != tip {
		t.Fatalf("ship.json head %q (want %s), %v:\n%s", rec.Head, tip, err, out)
	}
	if hasBranch(t, r.main) {
		t.Errorf("task branch kept:\n%s", out)
	}
	if _, err := os.Stat(tree); err == nil {
		t.Errorf("worktree kept:\n%s", out)
	}
	msg := r.sent("lead-1")
	if r.sends() != 1 || !strings.Contains(msg, "T1: merged into origin/main; horde watch ran horde done: session, worktree and branch removed") {
		t.Fatalf("sends=%d message:\n%s\ntick:\n%s", r.sends(), msg, out)
	}
}

func TestWatchTellsTheLeadOnceAboutATaskUnprovenFor3Days(t *testing.T) {
	r, taskDir, _, _, _ := agyRig(t)
	out := r.tick()
	if r.sends() != 0 || repoFileExists(filepath.Join(taskDir, "ship.json")) || !hasBranch(t, r.main) {
		t.Fatalf("first unproven tick: sends %d:\n%s", r.sends(), out)
	}
	ageState(t, r, 71*time.Hour) // under 3 days: tried again, nothing said
	r.tick()
	if r.sends() != 0 {
		t.Fatalf("a notice before 3 days:\n%s", r.sent("lead-1"))
	}
	ageState(t, r, 73*time.Hour)
	out = r.tick()
	msg := r.sent("lead-1")
	for _, want := range []string{"T1: merge not proven", "horde done --into <branch> ", "horde close ", "merge it"} {
		if !strings.Contains(msg, want) {
			t.Errorf("notice lacks %q:\n%s\ntick:\n%s", want, msg, out)
		}
	}
	if r.sends() != 1 {
		t.Fatalf("sends=%d:\n%s", r.sends(), out)
	}
	calls := r.doneGhCalls()
	ageState(t, r, 0)
	r.tick()
	ageState(t, r, 0)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("the notice was sent again: %d sends", r.sends())
	}
	if r.doneGhCalls() == calls {
		t.Errorf("tries stopped after the notice")
	}
	if !hasBranch(t, r.main) || repoFileExists(filepath.Join(taskDir, "ship.json")) {
		t.Errorf("the unproven task was closed")
	}
}

// A task without a stop check whose branch is gone cannot be proven: the notice comes after 3 days, horde done never runs.
func TestWatchTaskWithoutABranchGoesStraightToTheNotice(t *testing.T) {
	r, _, tree, _, _ := agyRig(t)
	testkit.Git(t, r.main, "worktree", "remove", "--force", tree)
	testkit.Git(t, r.main, "branch", "-q", "-D", "feature/task/T1")
	gone := filepath.Join(r.main, ".worktrees", "feature-task-T1")
	if err := os.MkdirAll(filepath.Dir(gone), 0o755); err != nil {
		t.Fatal(err)
	}
	r.sessionsFull(
		fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
		fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: gone, status: "error", tool: "antigravity"},
	)
	r.errorSeen("exec-1")
	out := r.tick()
	if r.sends() != 0 || !strings.Contains(out, "T1: merge not proven") {
		t.Fatalf("first tick: sends %d:\n%s", r.sends(), out)
	}
	ageState(t, r, 73*time.Hour)
	out = r.tick()
	if msg := r.sent("lead-1"); r.sends() != 1 || !strings.Contains(msg, "no task branch") || !strings.Contains(msg, "horde close ") {
		t.Fatalf("sends=%d message:\n%s\ntick:\n%s", r.sends(), msg, out)
	}
	if strings.Contains(r.deckLog(), "remove exec-1") || r.doneGhCalls() != 0 {
		t.Errorf("horde done ran:\n%s", r.deckLog())
	}
}

// A Claude executor writes report.json at its start: without a stop check it is still working, whatever its branch says.
func TestWatchNeverTouchesAClaudeTaskWithoutAStopCheck(t *testing.T) {
	for _, status := range []string{"running", "stopped"} {
		r, taskDir, tree, _, origin := doneWatchRig(t)
		if err := os.Remove(filepath.Join(taskDir, "stop-check.json")); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(taskDir, "report.json"), "{}\n")
		r.sessionsFull(
			fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
			fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: status, tool: "claude", claude: "claude-1"},
		)
		mergeCommit(t, r, origin)
		out := r.tick()
		if repoFileExists(filepath.Join(taskDir, "ship.json")) || !hasBranch(t, r.main) || r.doneGhCalls() != 0 ||
			strings.Contains(r.deckLog(), "remove exec-1") || strings.Contains(testkit.Read(t, filepath.Join(r.home, "watch.json")), "done_") {
			t.Errorf("%s Claude task touched:\n%s", status, out)
		}
		// the tick reads agent-deck as often as it does without the hookless check (no read of its own)
		reads := func() int { return strings.Count(r.deckLog(), " list --json -all") }
		before := reads()
		r.tick()
		with := reads() - before
		if err := os.Remove(filepath.Join(taskDir, "report.json")); err != nil {
			t.Fatal(err)
		}
		before = reads()
		r.tick()
		if without := reads() - before; with != without {
			t.Errorf("%s: %d agent-deck list -all reads per tick with the candidate, %d without", status, with, without)
		}
	}
}

// A hookless branch fast-forwarded into the base holds nothing that tells its work from the base's: done never runs,
// the lead hears of it after 3 days.
func TestWatchFastForwardedHooklessTaskGetsTheNotice(t *testing.T) {
	r, taskDir, _, _, origin := agyRig(t)
	testkit.Git(t, r.main, "push", "-q", "origin", "feature/task/T1:main")
	out := r.tick()
	if r.sends() != 0 || repoFileExists(filepath.Join(taskDir, "ship.json")) || !strings.Contains(out, "fast-forwarded") {
		t.Fatalf("first tick: sends %d:\n%s", r.sends(), out)
	}
	ageState(t, r, 73*time.Hour)
	out = r.tick()
	if msg := r.sent("lead-1"); r.sends() != 1 || !strings.Contains(msg, "horde close ") {
		t.Fatalf("sends=%d message:\n%s\ntick:\n%s", r.sends(), msg, out)
	}
	if r.doneGhCalls() != 0 || strings.Contains(r.deckLog(), "remove exec-1") || !hasBranch(t, r.main) {
		t.Errorf("horde done ran:\n%s", r.deckLog())
	}
	_ = origin
}

// The unproven notice keeps its offer through a failed agent-deck read, as the closed-task notice does.
func TestWatchUnprovenNoticeSurvivesADeckReadFailure(t *testing.T) {
	r, _, _, _, _ := agyRig(t)
	r.tick()
	ageState(t, r, 73*time.Hour)
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("sends=%d", r.sends())
	}
	all := testkit.Read(t, filepath.Join(r.fake, "all.json"))
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	r.tick()
	testkit.Write(t, filepath.Join(r.fake, "all.json"), all)
	ageState(t, r, 0)
	out := r.tick()
	r.tick()
	if r.sends() != 1 {
		t.Fatalf("the notice was sent again after a deck failure: %d sends\n%s", r.sends(), out)
	}
}

// A task with no stop check and no agent-deck session at all: its harness is unknown, so it is never tried; watch says
// so once per 30 minutes.
func TestWatchSaysWhenATasksHarnessIsUnknown(t *testing.T) {
	for _, row := range []string{"no row", "a row without a tool"} {
		t.Run(row, func(t *testing.T) { harnessUnknown(t, row == "no row") })
	}
}

func harnessUnknown(t *testing.T, noRow bool) {
	r, taskDir, tree, _, origin := agyRig(t)
	mergeCommit(t, r, origin)
	lead := fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"}
	if noRow {
		r.sessionsFull(lead)
	} else {
		r.sessionsFull(lead, fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: "stopped"})
	}
	const line = "T1: no stop check and no agent-deck session names its executor's tool"
	out := r.tick()
	if !strings.Contains(out, line) || repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 {
		t.Fatalf("first tick:\n%s", out)
	}
	if out = r.tick(); strings.Contains(out, line) {
		t.Errorf("said again within 30 minutes:\n%s", out)
	}
	ageState(t, r, 0)
	if out = r.tick(); !strings.Contains(out, line) {
		t.Errorf("not said after 30 minutes:\n%s", out)
	}
}

func TestWatchLaunchJSONInHooklessIdle(t *testing.T) {
	t.Run("no row with agy closes merged task", func(t *testing.T) {
		r, taskDir, tree, tip, origin := agyRig(t)
		mergeCommit(t, r, origin)
		testkit.Executable(t, filepath.Join(r.bin, "tmux"), "#!/bin/sh\n[ -z \"$TMUX\" ] || { echo \"inherited TMUX\" >&2; exit 1; }\n[ \"$2\" = list-panes ] && exit 0\nname=${4#=}\n[ -e \"$FAKE/alive.$name\" ] || { echo \"can't find session: $name\" >&2; exit 1; }\n")
		testkit.Write(t, filepath.Join(taskDir, "launch.json"), `{"harness":"agy","model":"gemini-4-neon-high","session":"exec-1","title":"T1","profile":"personal","ts":"2026-12-23T00:00:00Z"}`)
		r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
		out := r.tick()
		var rec struct{ Head string }
		data, err := os.ReadFile(filepath.Join(taskDir, "ship.json"))
		if err != nil || json.Unmarshal(data, &rec) != nil || rec.Head != tip {
			t.Fatalf("ship.json head %q (want %s), %v:\n%s", rec.Head, tip, err, out)
		}
		if hasBranch(t, r.main) {
			t.Errorf("task branch kept:\n%s", out)
		}
		if _, err := os.Stat(tree); err == nil {
			t.Errorf("worktree kept:\n%s", out)
		}
		if msg := r.sent("lead-1"); r.sends() != 1 || !strings.Contains(msg, "T1: merged into origin/main; horde watch ran horde done: session, worktree and branch removed") {
			t.Errorf("sends=%d message:\n%s\ntick:\n%s", r.sends(), msg, out)
		}
	})
	t.Run("stopped row without tool and agy closes merged task", func(t *testing.T) {
		r, taskDir, _, tip, origin := agyRig(t)
		mergeCommit(t, r, origin)
		testkit.Write(t, filepath.Join(taskDir, "launch.json"), `{"harness":"agy"}`)
		r.sessionsFull(
			fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
			fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: filepath.Join(r.main, ".worktrees", "feature-task-T1"), status: "stopped"},
		)
		out := r.tick()
		var rec struct{ Head string }
		data, err := os.ReadFile(filepath.Join(taskDir, "ship.json"))
		if err != nil || json.Unmarshal(data, &rec) != nil || rec.Head != tip {
			t.Fatalf("ship.json head %q (want %s), %v:\n%s", rec.Head, tip, err, out)
		}
	})
	for name, body := range map[string]string{
		"claude":    `{"harness":"claude"}`,
		"kimi":      `{"harness":"kimi"}`,
		"malformed": `{not json`,
	} {
		t.Run("no row with "+name+" stays unknown", func(t *testing.T) {
			r, taskDir, _, _, origin := agyRig(t)
			mergeCommit(t, r, origin)
			testkit.Write(t, filepath.Join(taskDir, "launch.json"), body)
			r.sessionsFull(fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"})
			const line = "T1: no stop check and no agent-deck session names its executor's tool"
			out := r.tick()
			if !strings.Contains(out, line) || repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 {
				t.Fatalf("expected unknown warn and no close:\n%s", out)
			}
		})
	}
	t.Run("live row without tool and agy closes nothing", func(t *testing.T) {
		r, taskDir, tree, _, origin := agyRig(t)
		mergeCommit(t, r, origin)
		testkit.Write(t, filepath.Join(taskDir, "launch.json"), `{"harness":"agy"}`)
		r.sessionsFull(
			fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
			fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: "waiting"},
		)
		out := r.tick()
		if repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 || strings.Contains(out, "no agent-deck session names its executor's tool") {
			t.Fatalf("live no-tool row should close nothing and not warn unknown:\n%s", out)
		}
	})
	t.Run("claude row wins over agy launch.json", func(t *testing.T) {
		r, taskDir, tree, _, origin := agyRig(t)
		mergeCommit(t, r, origin)
		testkit.Write(t, filepath.Join(taskDir, "launch.json"), `{"harness":"agy"}`)
		r.sessionsFull(
			fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
			fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: "stopped", tool: "claude"},
		)
		out := r.tick()
		if repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 || strings.Contains(out, "no agent-deck session names its executor's tool") {
			t.Fatalf("claude row should win over launch.json:\n%s", out)
		}
	})
	t.Run("tool row plus no-tool row does not use agy launch.json", func(t *testing.T) {
		r, taskDir, tree, _, origin := agyRig(t)
		mergeCommit(t, r, origin)
		testkit.Write(t, filepath.Join(taskDir, "launch.json"), `{"harness":"agy"}`)
		r.sessionsFull(
			fakeFullSession{id: "lead-1", title: "my-lead", profile: "personal", path: r.main, status: "waiting"},
			fakeFullSession{id: "exec-1", title: "T1", profile: "personal", path: tree, status: "stopped", tool: "kimi"},
			fakeFullSession{id: "exec-2", title: "T1", profile: "personal", path: tree, status: "stopped"},
		)
		const line = "T1: no stop check and no agent-deck session names its executor's tool"
		out := r.tick()
		if !strings.Contains(out, line) || repoFileExists(filepath.Join(taskDir, "ship.json")) || r.doneGhCalls() != 0 {
			t.Fatalf("expected unknown warn and no close:\n%s", out)
		}
	})
}

// A failed agent-deck read is made once per tick, however many hookless tasks are due.
func TestWatchDeckFailureIsReadOncePerTick(t *testing.T) {
	r, _, _, _, _ := agyRig(t)
	if err := os.Remove(filepath.Join(r.fake, "all.json")); err != nil {
		t.Fatal(err)
	}
	before := strings.Count(r.deckLog(), " list --json -all")
	_, out := horde(t, "watch", "--repo", r.main)
	if n := strings.Count(r.deckLog(), " list --json -all") - before; n != 1 {
		t.Errorf("%d list -all reads:\n%s", n, out)
	}
}

func TestWatchCloseMergedSkipsReopenedTaskWithFailedShip(t *testing.T) {
	r, taskDir, tree, tip, _ := doneWatchRig(t)
	base := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	scPath := filepath.Join(taskDir, "stop-check.json")
	shipPath := filepath.Join(taskDir, "ship.json")
	sendsPath := filepath.Join(taskDir, "sends.jsonl")
	testkit.Write(t, scPath, fmt.Sprintf(
		`{"ok":true,"session":"claude-1","tree":%q,"head":%q,"checked_at":%q}`, tree, tip, base.Add(-time.Minute).UTC().Format(time.RFC3339)))
	testkit.Write(t, shipPath, `{"ok":false,"last_line":"CI red"}`)
	testkit.Write(t, sendsPath, `{"at":"`+base.Add(time.Minute).UTC().Format(time.RFC3339)+`","kind":"fix-round","file":"/x/fix-round-1.md","result":"written"}`+"\n")
	for p, ts := range map[string]time.Time{scPath: base.Add(-time.Minute), shipPath: base, sendsPath: base.Add(time.Minute)} {
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	out := r.tick()
	if !hasBranch(t, r.main) {
		t.Errorf("task branch removed for reopened failed ship:\n%s", out)
	}
	if _, err := os.Stat(tree); err != nil {
		t.Errorf("worktree removed for reopened failed ship:\n%s", out)
	}
	if log := r.deckLog(); strings.Contains(log, "remove exec-1") {
		t.Errorf("live executor session removed for reopened failed ship:\n%s", log)
	}
	if r.sends() != 0 || strings.Contains(out, "merged into") {
		t.Errorf("reported reopened failed ship as merged: sends=%d\n%s\nmsg:\n%s", r.sends(), out, r.sent("lead-1"))
	}
}

func repoFileExists(p string) bool { _, err := os.Stat(p); return err == nil }
