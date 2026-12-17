package watch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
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
	return strings.Count(string(b), "gh ")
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

func repoFileExists(p string) bool { _, err := os.Stat(p); return err == nil }
