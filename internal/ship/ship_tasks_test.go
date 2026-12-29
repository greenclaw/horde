package ship

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

type shipTasksRig struct {
	t                  *testing.T
	main, origin, fake string
	bin                string
	start              string
}

const shipTasksFakeGH = `echo "gh $*" >> "$FAKE/log"
arg() { want="$1"; shift; while [ $# -gt 1 ]; do [ "$1" = "$want" ] && { printf '%s' "$2"; return; }; shift; done; }
og() { git --git-dir="$ORIGIN" "$@"; }
case "$1 $2" in
"pr list")
  if [ -n "$FAKE_PR_LIST_FAIL_AFTER_CREATE" ] && [ -e "$FAKE/create_ran" ]; then
    echo "network error" >&2
    exit 1
  fi
  if [ -n "$FAKE_PR_LIST_LAG_AFTER_CREATE" ] && [ -e "$FAKE/create_ran" ]; then
    n=$(cat "$FAKE/lag_n" 2>/dev/null || echo 0)
    if [ "$FAKE_PR_LIST_LAG_AFTER_CREATE" = "always" ] || [ "$n" -lt "$FAKE_PR_LIST_LAG_AFTER_CREATE" ]; then
      echo $((n+1)) > "$FAKE/lag_n"
      echo '[]'
      exit 0
    fi
  fi
  head=$(arg --head "$@")
  for f in "$FAKE"/pr*.branch; do
    [ -e "$f" ] && [ "$(cat "$f")" = "$head" ] || continue
    n=$(basename "$f" .branch | cut -c3-)
    echo "[{\"number\":$n,\"state\":\"$(cat "$FAKE/pr$n.state" 2>/dev/null || echo OPEN)\",\"baseRefName\":\"$(cat "$FAKE/pr$n.base")\",\"isCrossRepository\":false}]"; exit 0
  done
  echo '[]' ;;
"pr create")
  : > "$FAKE/create_ran"
  if [ -n "$FAKE_KILL_FAIL" ]; then
    kill -TERM "$FAKE_KILL_FAIL"
    exit 1
  fi
  head=$(arg --head "$@"); n=7; while [ -e "$FAKE/pr$n.branch" ]; do n=$((n+1)); done
  printf '%s' "$head" > "$FAKE/pr$n.branch"; arg --base "$@" > "$FAKE/pr$n.base"
  arg --title "$@" > "$FAKE/pr$n.title"; arg --body "$@" > "$FAKE/pr$n.body"
  og update-ref "refs/pull/$n/head" "refs/heads/$head"
  if [ -n "$FAKE_KILL_AFTER_OPEN" ]; then
    kill -TERM "$FAKE_KILL_AFTER_OPEN"
    exit 1
  fi
  if [ -n "$FAKE_CREATE_FAIL_AFTER_OPEN" ]; then
    echo 'Post "https://api.github.com/graphql": EOF' >&2
    exit 1
  fi
  echo "https://example.invalid/pull/$n" ;;
"pr view") n=$3; br=$(cat "$FAKE/pr$n.branch")
  case "$5" in
  state) echo '{"state":"MERGED"}' ;;
  baseRefName*) echo "{\"baseRefName\":\"$(cat "$FAKE/pr$n.base")\",\"isCrossRepository\":false}" ;;
  title,body) echo "{\"title\":\"$(cat "$FAKE/pr$n.title")\",\"body\":\"\"}" ;;
  *) oid=$(og rev-parse -q --verify "refs/heads/$br" || og rev-parse "refs/pull/$n/head")
    og update-ref "refs/pull/$n/head" "$oid"
    echo "{\"headRefOid\":\"$oid\",\"headRefName\":\"$br\",\"isCrossRepository\":false}" ;;
  esac ;;
esac
`

func newShipTasksRig(t *testing.T, shipCmd string, extraProfile ...string) *shipTasksRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	r := &shipTasksRig{
		t:      t,
		main:   mainDir,
		origin: filepath.Join(t.TempDir(), "origin.git"),
		fake:   t.TempDir(),
		bin:    t.TempDir(),
	}
	testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), ".horde/\n.worktrees/\n")
	r.start = testkit.Git(t, mainDir, "rev-parse", "HEAD")
	testkit.Git(t, mainDir, "init", "-q", "--bare", "-b", "main", r.origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", r.origin)
	testkit.Git(t, mainDir, "push", "-q", "origin", "main")
	if err := os.MkdirAll(filepath.Join(mainDir, ".horde", "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	profile := "Ship command (optional, must end with DONE on stdout): " + shipCmd + "\n" + strings.Join(extraProfile, "\n") + "\n"
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), profile)
	for name, script := range map[string]string{
		"gh":         shipTasksFakeGH,
		"agent-deck": "if [ \"$1 $2\" = \"profile list\" ]; then echo '" + testkit.DeckProfiles + "'; else echo '[]'; fi\n",
		"tmux":       "true\n",
	} {
		path := filepath.Join(r.bin, name)
		testkit.Write(t, path, "#!/bin/sh\n"+script)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", r.bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", r.fake)
	t.Setenv("ORIGIN", r.origin)
	t.Setenv("FAKE_KILL_FAIL", "")
	t.Setenv("FAKE_KILL_AFTER_OPEN", "")
	t.Setenv("FAKE_CREATE_FAIL_AFTER_OPEN", "")
	t.Setenv("FAKE_PR_LIST_FAIL_AFTER_CREATE", "")
	t.Setenv("FAKE_PR_LIST_LAG_AFTER_CREATE", "")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.invalid")
	}
	return r
}

type shipTasksItem struct{ id, dir, tree, head string }

func (r *shipTasksRig) commit(dir, rel, content, msg string) string {
	r.t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, p, content)
	testkit.Git(r.t, dir, "add", "--", rel)
	testkit.Git(r.t, dir, "commit", "-qm", msg)
	return testkit.Git(r.t, dir, "rev-parse", "HEAD")
}

func (r *shipTasksRig) task(id, file, content string) shipTasksItem {
	r.t.Helper()
	q := shipTasksItem{
		id:   id,
		dir:  filepath.Join(r.main, ".horde", "tasks", id),
		tree: filepath.Join(r.main, ".worktrees", id),
	}
	testkit.Git(r.t, r.main, "worktree", "add", "-q", q.tree, "-b", "task/"+id, r.start)
	q.head = r.commit(q.tree, file, content, "work "+id)
	if err := os.MkdirAll(q.dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	brief := "# Task " + id + ": title of " + id + "\n" +
		"Ticket: none     Base: main @ " + r.start[:7] + "\n" +
		"## Run config\nMode: session\n" +
		"## Stage owners\n" +
		"Spec:               lead (below)\n" +
		"Spec-vs-code check: executor\n" +
		"Implement:          executor\n" +
		"Checks:             executor (every \"Done when\" line)\n" +
		"Package review:     none\n" +
		"Fix rounds:         executor (same one)\n" +
		"Live smoke:         none\n\n" +
		"## Done when\n" +
		"- `go test ./...` passes\n" +
		"- Behaviour: the thing works\n" +
		"- Smoke: none\n\n" +
		"## If blocked\nx\n"
	testkit.Write(r.t, filepath.Join(q.dir, "brief.md"), brief)
	rep := `{
  "task_id": "` + id + `",
  "status": "success",
  "summary": "summary of ` + id + `",
  "decisions_made": [],
  "deviations": [],
  "shared_file_requests": [],
  "residual_risk": [],
  "lessons": []
}`
	repPath := filepath.Join(q.dir, "report.json")
	testkit.Write(r.t, repPath, rep)
	sum := report.FileSum(repPath)
	sc := `{"ok":true,"report_sha256":"` + sum + `","head":"` + q.head + `","dirty":false,"tree":"` + q.tree + `"}`
	testkit.Write(r.t, filepath.Join(q.dir, "stop-check.json"), sc)
	return q
}

func (r *shipTasksRig) originRef(ref string) string {
	return testkit.Git(r.t, r.origin, "for-each-ref", "--format=%(objectname)", ref)
}

func runShip(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := RunShip(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// Case 1 (#34, updated for FIX-SHIP2 round 3): Ctrl-C (signal) while gh pr create runs and fails exits 130 with the
// unified unknown-PR message and keeps the pushed integration branch on origin so an un-listed PR is never closed.
func TestShipTasksSignalDuringPRCreateFailureExits130AndKeepsBranch(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_KILL_FAIL", strconv.Itoa(os.Getpid()))

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 130 {
		t.Errorf("exit = %d, want 130\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "interrupted") || !strings.Contains(stderr, "look on GitHub whether a pull request for it is open before you go on") {
		t.Errorf("stderr = %q, want interrupted + unified unknown-PR message", stderr)
	}
	if strings.Contains(stderr, "was pushed and deleted again") {
		t.Errorf("stderr should not claim branch was deleted: %q", stderr)
	}
	if got := r.originRef("refs/heads/integration/*"); got == "" {
		t.Errorf("integration branch was deleted from origin")
	}
	if got := testkit.Git(t, r.main, "branch", "--list", "integration/*"); got != "" {
		t.Errorf("local integration branch left: %s", got)
	}
	if list := testkit.Git(t, r.main, "worktree", "list"); len(strings.Split(list, "\n")) != 4 {
		t.Errorf("want 4 worktrees:\n%s", list)
	}
}

func TestShipTasksSignalDuringOpenPRAfterCreateFailKeepsBothReasons(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_CREATE_FAIL_AFTER_OPEN", "1")
	ghOverride := "if [ \"$1 $2\" = \"pr list\" ] && [ -e \"$FAKE/create_ran\" ]; then\n" +
		"  kill -TERM " + strconv.Itoa(os.Getpid()) + "; echo 'network error' >&2; exit 1\n" +
		"fi\n" + shipTasksFakeGH
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 130 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 130)", code, stdout, stderr)
	}
	branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
	for _, want := range []string{"interrupted", branch + " is on origin (", "EOF", "network error", "look on GitHub whether a pull request for it is open before you go on"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if got := r.originRef("refs/heads/" + branch); got == "" {
		t.Fatalf("integration branch %s was deleted from origin", branch)
	}
}

// Case 2 (#34): a failed git worktree remove during build cleanup leaves the scratch directory intact and reports it.
func TestShipTasksFailedWorktreeRemoveKeepsDirectoryAndReportsIt(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")

	// Wrap git so only `git ... worktree remove ...` fails.
	gitWrap := "#!/bin/sh\n" +
		"case \" $* \" in\n" +
		"  *\" worktree remove \"*) echo \"simulated worktree remove failure\" >&2; exit 1 ;;\n" +
		"esac\n" +
		"exec '" + testkit.RealGit + "' \"$@\"\n"
	gitWrapPath := filepath.Join(r.bin, "git")
	testkit.Write(t, gitWrapPath, gitWrap)
	if err := os.Chmod(gitWrapPath, 0o755); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	// Find the left-behind integration worktree from git worktree list --porcelain.
	out, err := exec.Command(testkit.RealGit, "-C", r.main, "worktree", "list", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatalf("worktree list: %v\n%s", err, out)
	}
	var wtPath, wtBranch string
	var prunable bool
	for _, block := range strings.Split(strings.TrimSpace(string(out)), "\n\n") {
		if !strings.Contains(block, "horde-integration-") {
			continue
		}
		for _, line := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				wtPath = p
			}
			if br, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
				wtBranch = br
			}
			if strings.HasPrefix(line, "prunable") {
				prunable = true
			}
		}
	}
	if wtPath == "" {
		t.Fatalf("expected integration worktree registration to remain\nporcelain:\n%s\nstderr:\n%s", out, stderr)
	}
	scratchDir := filepath.Dir(wtPath)
	t.Cleanup(func() {
		_ = exec.Command(testkit.RealGit, "-C", r.main, "worktree", "remove", "--force", wtPath).Run()
		_ = os.RemoveAll(scratchDir)
		if wtBranch != "" {
			_ = exec.Command(testkit.RealGit, "-C", r.main, "branch", "-D", wtBranch).Run()
		}
	})

	if _, err := os.Stat(wtPath); err != nil {
		t.Errorf("worktree directory %s was deleted after failed worktree remove: %v", wtPath, err)
	}
	if prunable {
		t.Errorf("worktree registration went stale (prunable):\n%s", out)
	}
	scratchBase := filepath.Base(scratchDir)
	if !strings.Contains(stderr, "horde: left behind:") || !strings.Contains(stderr, scratchBase) || !strings.Contains(stderr, "kept") {
		t.Errorf("stderr should name the kept scratch directory %s:\n%s", scratchDir, stderr)
	}
}

// Case 3 & 4 (#64): on --tasks, when a task with a base merge has its tip already in base (e.g. re-run after merge),
// the refusal names the task tip rather than the integration PR.
func TestShipTasksBaseMergeAlreadyInBaseNamesTaskTip(t *testing.T) {
	// Ship command merges PR #7 into origin/main and fails (simulating failure past merge, e.g. at install).
	shipCmd := `git --git-dir="$ORIGIN" update-ref refs/heads/main refs/pull/7/head; echo BOOM; exit 2`
	r := newShipTasksRig(t, shipCmd, "Post-accept paths: docs/**")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")

	// Advance origin/main and merge it into task A after acceptance, plus a post-accept docs commit.
	baseCommit := r.commit(r.main, "base.txt", "base\n", "advance main")
	testkit.Git(t, r.main, "push", "-q", "origin", baseCommit+":refs/heads/main")
	testkit.Git(t, a.tree, "merge", "--no-ff", "-m", "merge main", baseCommit)
	aTip := r.commit(a.tree, "docs/note.md", "note\n", "post-accept docs")

	// Build integration pull request pr:#7.
	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 0 {
		t.Fatalf("build exit = %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	prHead := r.originRef("refs/pull/7/head")
	review := testkit.ReviewFile(t, "integration review ok\n")

	// First ship attempt passes gates, merges PR #7 into origin/main, then fails with exit 2.
	code, stdout, stderr = runShip("--tasks", a.dir, b.dir, "7", "--review", review, "--head", prHead)
	if code != 2 {
		t.Fatalf("first ship exit = %d, want 2\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}

	// Re-run after merge: refused because task A's tip is already in main, and the refusal must name the tip, not PR 7.
	code, stdout, stderr = runShip("--tasks", a.dir, b.dir, "7", "--review", review, "--head", prHead)
	want := "task A: the tip " + aTip + " is already in main; horde ship cannot tell what the merges brought in; the executor must claim completion again"
	if code != 1 || !strings.Contains(stdout, want) {
		t.Errorf("re-run got (%d, %q, stderr=%q), want exit 1 containing %q", code, stdout, stderr, want)
	}
	if strings.Contains(stdout, "pull request pr:#7") {
		t.Errorf("refusal should name task tip, not integration PR 7: %q", stdout)
	}
}

// Risk item 2a: if GitHub already opened the PR before gh pr create failed under a signal, keep the branch and report the PR.
func TestShipTasksSignalDuringPRCreateAfterPRWasOpenedKeepsBranchAndReturnsPR(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_KILL_AFTER_OPEN", strconv.Itoa(os.Getpid()))

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 0 || !strings.Contains(stdout, "integration pull request pr:#7 at ") {
		t.Errorf("got (%d, stdout=%q, stderr=%q), want exit 0 with integration pull request pr:#7", code, stdout, stderr)
	}
	if strings.Contains(stderr, "interrupted") {
		t.Errorf("stderr should not claim interrupted when PR #7 was already opened: %q", stderr)
	}
	if got := r.originRef("refs/heads/integration/*"); got == "" {
		t.Error("integration branch was deleted even though PR #7 was opened")
	}
}

// Risk item 2b: if openPR fails after a signal during gh pr create, exit 130 without deleting the branch or claiming no PR was opened.
func TestShipTasksSignalDuringPRCreateUnknownPRStatusKeepsBranchAndExits130(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_KILL_FAIL", strconv.Itoa(os.Getpid()))
	t.Setenv("FAKE_PR_LIST_FAIL_AFTER_CREATE", "1")

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 130 {
		t.Errorf("exit = %d, want 130\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "interrupted") || !strings.Contains(stderr, "look on GitHub whether a pull request for it is open before you go on") {
		t.Errorf("stderr = %q, want unified unknown-PR message", stderr)
	}
	if strings.Contains(stderr, "no pull request was opened") || strings.Contains(stderr, "no pull request was listed") {
		t.Errorf("stderr should not claim no pull request existed when openPR failed: %q", stderr)
	}
	if got := r.originRef("refs/heads/integration/*"); got == "" {
		t.Error("integration branch was deleted even though PR status was unknown")
	}
}

// Risk item 4 & reviewer F1: checkPostAccept/checkBaseMerge use "tip" rather than "PR head"/"pull request" across
// all three refusal texts when pr == 0, while keeping the PR wording when pr > 0.
func TestCheckPostAcceptZeroPRNamesTip(t *testing.T) {
	// 1. Missing local commit.
	mainDir, _ := testkit.Repo(t)
	accepted := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	missing := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	_, reason0, lead0 := checkPostAccept(mainDir, "main", accepted, missing, 0, []string{"docs/**"}, "")
	want0 := "tip " + missing + " not found locally; git fetch first"
	if !lead0 || reason0 != want0 {
		t.Errorf("missing pr=0: got (%q, %v), want (%q, true)", reason0, lead0, want0)
	}
	_, reason7, lead7 := checkPostAccept(mainDir, "main", accepted, missing, 7, []string{"docs/**"}, "")
	want7 := "PR head " + missing + " not found locally; git fetch first"
	if !lead7 || reason7 != want7 {
		t.Errorf("missing pr=7: got (%q, %v), want (%q, true)", reason7, lead7, want7)
	}

	// 2. Accepted head off first-parent line (task branch merged into another branch).
	testkit.Git(t, mainDir, "branch", "side", accepted)
	testkit.Write(t, filepath.Join(mainDir, "task.txt"), "task\n")
	testkit.Git(t, mainDir, "add", "task.txt")
	testkit.Git(t, mainDir, "commit", "-qm", "task work")
	taskAccepted := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	testkit.Git(t, mainDir, "checkout", "-q", "side")
	testkit.Write(t, filepath.Join(mainDir, "side.txt"), "side\n")
	testkit.Git(t, mainDir, "add", "side.txt")
	testkit.Git(t, mainDir, "commit", "-qm", "side work")
	testkit.Git(t, mainDir, "merge", "--no-ff", "-m", "merge task into side", taskAccepted)
	offFirstParent := testkit.Git(t, mainDir, "rev-parse", "HEAD")

	_, reason0, lead0 = checkPostAccept(mainDir, "main", taskAccepted, offFirstParent, 0, []string{"docs/**"}, "")
	want0 = "merge commit " + offFirstParent + ", and the accepted head is not on the tip's first-parent line"
	if lead0 || reason0 != want0 {
		t.Errorf("first-parent pr=0: got (%q, %v), want (%q, false)", reason0, lead0, want0)
	}
	_, reason7, lead7 = checkPostAccept(mainDir, "main", taskAccepted, offFirstParent, 7, []string{"docs/**"}, "")
	want7 = "merge commit " + offFirstParent + ", and the accepted head is not on the pull request head's first-parent line"
	if lead7 || reason7 != want7 {
		t.Errorf("first-parent pr=7: got (%q, %v), want (%q, false)", reason7, lead7, want7)
	}

	// 3. Merge on first-parent line when brief's Base names no branch (base == "").
	testkit.Git(t, mainDir, "checkout", "-q", "main")
	testkit.Git(t, mainDir, "merge", "--no-ff", "-m", "merge side into main", "side~1")
	mergeOnFirst := testkit.Git(t, mainDir, "rev-parse", "HEAD")

	_, reason0, lead0 = checkPostAccept(mainDir, "", taskAccepted, mergeOnFirst, 0, []string{"docs/**"}, "")
	want0 = baseMergeStep + "merge commit " + mergeOnFirst + " in the tip, but the brief's Base line names no branch; write it as Base: <branch> @ <sha> and run horde ship again"
	if !lead0 || reason0 != want0 {
		t.Errorf("no-base pr=0: got (%q, %v), want (%q, true)", reason0, lead0, want0)
	}
	_, reason7, lead7 = checkPostAccept(mainDir, "", taskAccepted, mergeOnFirst, 7, []string{"docs/**"}, "")
	want7 = baseMergeStep + "merge commit " + mergeOnFirst + " in the pull request, but the brief's Base line names no branch; write it as Base: <branch> @ <sha> and run horde ship again"
	if !lead7 || reason7 != want7 {
		t.Errorf("no-base pr=7: got (%q, %v), want (%q, true)", reason7, lead7, want7)
	}
}

// A single-branch clone tracking only main must still update origin/<base> when shipBuild fetches, so an
// already-merged task on a non-default base is refused instead of integrated again.
func TestShipBuildSingleBranchFetchSeesMergedTask(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	testkit.Git(t, r.main, "checkout", "-q", "-b", "dev")
	base := r.commit(r.main, "dev.txt", "dev\n", "dev start")
	testkit.Git(t, r.main, "push", "-q", "origin", "dev")
	testkit.Git(t, r.main, "checkout", "-q", "main")
	// Limit origin's default fetch refspec to main, as `git clone --single-branch --branch main` does.
	testkit.Git(t, r.main, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
	r.start = base
	a := r.task("A", "ta.txt", "a\n")
	b := r.task("B", "tb.txt", "b\n")
	for _, q := range []shipTasksItem{a, b} {
		bp := filepath.Join(q.dir, "brief.md")
		testkit.Write(t, bp, strings.Replace(testkit.Read(t, bp), "Base: main @ ", "Base: dev @ ", 1))
	}
	// Merge A into dev on origin after refs/remotes/origin/dev was captured at base.
	seed := filepath.Join(t.TempDir(), "seed")
	testkit.Git(t, r.main, "clone", "-q", "-b", "dev", r.origin, seed)
	testkit.Git(t, seed, "fetch", "-q", r.main, "task/A")
	testkit.Git(t, seed, "merge", "-q", "--no-ff", "-m", "merge A", a.head)
	testkit.Git(t, seed, "push", "-q", "origin", "dev")

	var out, errOut bytes.Buffer
	code := RunShip([]string{"--tasks", a.dir, b.dir}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "is already in origin/dev, there is nothing to integrate") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

// fetchOriginBranch preserves the underlying *exec.ExitError chain while keeping the short error wording.
func TestFetchOriginBranchUnwrapsExitError(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	err := fetchOriginBranch(NetTimeout, r.main, "missing")
	var ee *exec.ExitError
	if err == nil || !errors.As(err, &ee) || ee.ExitCode() != 128 {
		t.Fatalf("err=%v (want *exec.ExitError with exit code 128)", err)
	}
	if !strings.Contains(err.Error(), "git fetch origin missing:") || !strings.Contains(err.Error(), "couldn't find remote ref missing") {
		t.Fatalf("unexpected error text: %v", err)
	}
}

func noShipSleep(t *testing.T) *int {
	t.Helper()
	sleeps := 0
	old := ShipSleep
	ShipSleep = func(time.Duration) { sleeps++ }
	t.Cleanup(func() { ShipSleep = old })
	return &sleeps
}

func TestShipTasksPRCreateFailAfterOpen(t *testing.T) {
	t.Run("returns PR", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		t.Setenv("FAKE_CREATE_FAIL_AFTER_OPEN", "1")

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 0 || !strings.Contains(stdout, "integration pull request pr:#7 at ") {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 0 with integration pull request pr:#7)", code, stdout, stderr)
		}
		if _, err := os.Stat(filepath.Join(r.fake, "pr8.branch")); err == nil {
			t.Fatalf("opened duplicate PR #8")
		}
	})

	t.Run("both fail names both", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		t.Setenv("FAKE_CREATE_FAIL_AFTER_OPEN", "1")
		t.Setenv("FAKE_PR_LIST_FAIL_AFTER_CREATE", "1")

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 1 {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
		}
		branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
		head := r.originRef("refs/heads/" + branch)
		wantNext := "look on GitHub whether a pull request for it is open before you go on; if one is, review it and run horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head + "; if none is, build again"
		for _, want := range []string{branch + " is on origin (", "EOF", "network error", wantNext} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
	})
}

func TestShipTasksPRLag(t *testing.T) {
	t.Run("retries then succeeds", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		t.Setenv("FAKE_PR_LIST_LAG_AFTER_CREATE", "2")
		sleeps := noShipSleep(t)

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 0 || !strings.Contains(stdout, "integration pull request pr:#7 at ") {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 0 with integration pull request pr:#7)", code, stdout, stderr)
		}
		if *sleeps != 2 {
			t.Fatalf("sleeps=%d, want 2", *sleeps)
		}
	})

	t.Run("exhausted", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		t.Setenv("FAKE_PR_LIST_LAG_AFTER_CREATE", "always")
		sleeps := noShipSleep(t)

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 1 {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
		}
		branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
		head := r.originRef("refs/heads/" + branch)
		wantNext := "look on GitHub whether a pull request for it is open before you go on; if one is, review it and run horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head + "; if none is, build again"
		for _, want := range []string{branch + " is on origin (no open pull request listed yet)", wantNext} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if *sleeps != openPRRetries {
			t.Fatalf("sleeps=%d, want %d", *sleeps, openPRRetries)
		}
	})

	t.Run("shipOpen", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a := r.task("A", "a1.txt", "a\n")
		t.Setenv("FAKE_PR_LIST_LAG_AFTER_CREATE", "always")
		sleeps := noShipSleep(t)

		code, stdout, stderr := runShip(a.dir)
		want := "task/A is on origin (no open pull request listed yet); look on GitHub whether a pull request for it is open before you go on, then run the command again"
		if code != 1 || !strings.Contains(stderr, want) {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1 containing %q)", code, stdout, stderr, want)
		}
		if *sleeps != openPRRetries {
			t.Fatalf("sleeps=%d, want %d", *sleeps, openPRRetries)
		}
	})
}

func TestShipTasksPushFailAfterLandNamesDeleteCommand(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")

	gitWrap := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-C\" ]; then c=\"$3\"; else c=\"$1\"; fi\n" +
		"if [ \"$c\" = \"push\" ] && [ ! -e \"$FAKE/push_failed_once\" ]; then\n" +
		"  : > \"$FAKE/push_failed_once\"\n" +
		"  '" + testkit.RealGit + "' \"$@\"\n" +
		"  echo 'fatal: the remote end hung up unexpectedly' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"exec '" + testkit.RealGit + "' \"$@\"\n"
	testkit.Executable(t, filepath.Join(r.bin, "git"), gitWrap)

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 1 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
	}
	branch := strings.TrimPrefix(testkit.Git(t, r.origin, "for-each-ref", "--format=%(refname)", "refs/heads/integration/"), "refs/heads/")
	if branch == "" {
		t.Fatalf("integration branch should remain on origin (words only, no deletion); stderr:\n%s", stderr)
	}
	for _, want := range []string{"may stand on origin", "git push origin --delete refs/heads/" + branch} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestShipTasksSignalDuringPRLagExits130AndKeepsBranch(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_PR_LIST_LAG_AFTER_CREATE", "always")
	old := ShipSleep
	ShipSleep = func(time.Duration) { _ = syscall.Kill(os.Getpid(), syscall.SIGTERM) }
	t.Cleanup(func() { ShipSleep = old })

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 130 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 130)", code, stdout, stderr)
	}
	branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
	head := r.originRef("refs/heads/" + branch)
	wantNext := "look on GitHub whether a pull request for it is open before you go on; if one is, review it and run horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head + "; if none is, build again"
	for _, want := range []string{"interrupted", branch + " is on origin (no open pull request listed yet)", wantNext} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if head == "" {
		t.Fatalf("integration branch %s was deleted from origin", branch)
	}
}

func TestShipTasksMergedPR(t *testing.T) {
	t.Run("shipBuild with signal", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		ghOverride := strings.Replace(shipTasksFakeGH,
			`printf '%s' "$head" > "$FAKE/pr$n.branch"`,
			`printf '%s' "$head" > "$FAKE/pr$n.branch"; echo MERGED > "$FAKE/pr$n.state"`,
			1,
		)
		ghOverride = strings.Replace(ghOverride,
			`echo "https://example.invalid/pull/$n" ;;`,
			`kill -TERM `+strconv.Itoa(os.Getpid())+`; exit 1 ;;`,
			1,
		)
		testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 1 || !strings.Contains(stderr, "already merged as pr:#7") {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1 with already merged as pr:#7)", code, stdout, stderr)
		}
		if r.originRef("refs/heads/"+strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))) == "" {
			t.Fatalf("integration branch was deleted from origin")
		}
	})

	t.Run("shipOpen", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a := r.task("A", "a1.txt", "a\n")
		ghOverride := strings.Replace(shipTasksFakeGH,
			`printf '%s' "$head" > "$FAKE/pr$n.branch"`,
			`printf '%s' "$head" > "$FAKE/pr$n.branch"; echo MERGED > "$FAKE/pr$n.state"`,
			1,
		)
		testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

		code, stdout, stderr := runShip(a.dir)
		want := "already merged as pr:#7; run horde ship " + a.dir + " 7"
		if code != 1 || !strings.Contains(stdout, want) {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1 containing %q)", code, stdout, stderr, want)
		}
	})
}

// A closed task (closed.json) is refused by preShip, --tasks, and right before the ship command runs.
func TestShipRefusesClosedTask(t *testing.T) {
	t.Run("check and tasks", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a := r.task("A", "a1.txt", "a\n")
		b := r.task("B", "b1.txt", "b\n")
		closedPath := filepath.Join(a.dir, "closed.json")
		testkit.Write(t, closedPath, `{"reason":"superseded by C"}`)

		for _, args := range [][]string{{"--check", a.dir}, {"--tasks", a.dir, b.dir}, {"--tasks", b.dir, a.dir}} {
			code, stdout, stderr := runShip(args...)
			if code != 1 || !strings.Contains(stdout, "superseded by C") || !strings.Contains(stdout, "remove "+closedPath) {
				t.Fatalf("%v: exit=%d stdout=%q stderr=%q (want exit 1 naming reason and removal)", args, code, stdout, stderr)
			}
		}
	})

	t.Run("closed during gh pr view", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "shipped.marker")
		r := newShipTasksRig(t, "sh -c 'echo ran > "+marker+"; echo DONE'")
		a := r.task("A", "a1.txt", "a\n")
		testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
		testkit.Write(t, filepath.Join(r.fake, "pr7.branch"), "task/A")
		testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "main")
		testkit.Write(t, filepath.Join(r.fake, "pr7.title"), "task A")
		closedPath := filepath.Join(a.dir, "closed.json")
		ghOverride := strings.Replace(shipTasksFakeGH,
			`title,body)`,
			`title,body) printf '{"reason":"abandoned"}' > "$CLOSED_PATH";`,
			1,
		)
		t.Setenv("CLOSED_PATH", closedPath)
		testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

		code, stdout, stderr := runShip("--keep", a.dir, "7")
		if _, err := os.Stat(marker); code != 1 || err == nil || !strings.Contains(stdout, "abandoned") || !strings.Contains(stdout, "remove "+closedPath) {
			t.Fatalf("ship ran on a task closed during gh pr view (exit=%d ran=%v stdout=%q stderr=%q)", code, err == nil, stdout, stderr)
		}
	})

	t.Run("closed during CarryLeadChecks", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "shipped.marker")
		r := newShipTasksRig(t, "sh -c 'echo ran > "+marker+"; echo DONE'", "Lead checks before ship: smoke", "Post-accept paths: docs/**")
		a := r.task("A", "a1.txt", "a\n")
		h1 := testkit.Git(t, a.tree, "rev-parse", "HEAD")
		if err := os.MkdirAll(filepath.Join(a.tree, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(a.tree, "docs", "n.md"), "note\n")
		testkit.Git(t, a.tree, "add", "docs/n.md")
		testkit.Git(t, a.tree, "commit", "-q", "-m", "docs")
		h2 := testkit.Git(t, a.tree, "rev-parse", "HEAD")
		testkit.Write(t, filepath.Join(a.dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{
			OK: true, Head: h2, Tree: a.tree, ReportSHA256: report.FileSum(filepath.Join(a.dir, "report.json")),
			CheckedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}))
		if err := os.MkdirAll(filepath.Join(a.dir, "preship"), 0o700); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(a.dir, "preship", "smoke.json"), `{"check":"smoke","result":"pass","head":"`+h1+`","ts":"2026-12-27T00:00:00Z"}`)
		testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
		testkit.Write(t, filepath.Join(r.fake, "pr7.branch"), "task/A")
		testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "main")
		testkit.Write(t, filepath.Join(r.fake, "pr7.title"), "task A")

		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		closedPath := filepath.Join(a.dir, "closed.json")
		bin := t.TempDir()
		t.Setenv("REAL_GIT", realGit)
		t.Setenv("CLOSED_PATH", closedPath)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\n"+
			"if [ \"$1\" = \"-C\" ] && [ \"$3\" = \"rev-list\" ] && [ ! -e \"$CLOSED_PATH\" ]; then\n"+
			"  printf '{\"reason\":\"closed during carry\"}' > \"$CLOSED_PATH\"\n"+
			"fi\n"+
			"exec \"$REAL_GIT\" \"$@\"\n")

		code, stdout, stderr := runShip("--keep", a.dir, "7")
		if _, err := os.Stat(marker); code != 1 || err == nil || !strings.Contains(stdout, "closed during carry") || !strings.Contains(stdout, "remove "+closedPath) {
			t.Fatalf("ship ran on a task closed during CarryLeadChecks (exit=%d ran=%v stdout=%q stderr=%q)", code, err == nil, stdout, stderr)
		}
	})
}

// When ship --tasks refuses PR text before pushing, its temporary integration branch is removed, so it must not
// tell the caller to open the PR by hand with that branch.
func TestShipTasksTextRefusalWording(t *testing.T) {
	r := newShipTasksRig(t, "true")
	a := r.task("A", "a1.txt", "a\n")
	b := r.task("B", "b1.txt", "b\n")
	bp := filepath.Join(a.dir, "brief.md")
	testkit.Write(t, bp, strings.Replace(testkit.Read(t, bp), "title of A", "see ~/work/private/notes.md", 1))

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	combined := stdout + stderr
	if code != 1 || !strings.Contains(combined, "PR text:") {
		t.Fatalf("expected PR text refusal (exit 1), got exit %d: %q", code, combined)
	}
	if strings.Contains(combined, "open the pull request yourself with a clean text and run horde ship with its number") {
		t.Fatalf("ship --tasks told user to open a PR from the deleted integration branch: %q", combined)
	}
}

func TestShipPrintedCommandsQuoteSpacedPath(t *testing.T) {
	split := func(s string) []string {
		out, err := exec.Command("sh", "-c", `printf '%s\0' `+s).Output()
		if err != nil {
			t.Fatalf("sh split %q failed: %v", s, err)
		}
		return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	}
	parent := filepath.Join(t.TempDir(), "my repo")
	origin := filepath.Join(t.TempDir(), "origin.git")
	main := filepath.Join(parent, "main")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, ".", "init", "-q", "--bare", "-b", "main", origin)
	testkit.Git(t, ".", "clone", "-q", origin, main)
	testkit.Git(t, main, "config", "user.email", "t@example.invalid")
	testkit.Git(t, main, "config", "user.name", "Test")
	testkit.Write(t, filepath.Join(main, "base.txt"), "base\n")
	testkit.Git(t, main, "add", "base.txt")
	testkit.Git(t, main, "commit", "-q", "-m", "base")
	testkit.Git(t, main, "push", "-q", "-u", "origin", "main")
	base := testkit.Git(t, main, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(main, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".git", "info", "exclude"), ".horde/\n.worktrees/\n")
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), "## Ship\nShip command: true\n## Review\nPackage review: none\n")

	makeTask := func(id, file string) string {
		wt := filepath.Join(main, ".worktrees", "feature-task-"+id)
		testkit.Git(t, main, "worktree", "add", "-q", "-b", "feature/task/"+id, wt, base)
		testkit.Write(t, filepath.Join(wt, file), id+"\n")
		testkit.Git(t, wt, "add", file)
		testkit.Git(t, wt, "commit", "-q", "-m", "feat: "+id)
		head := testkit.Git(t, wt, "rev-parse", "HEAD")
		dir := filepath.Join(main, ".horde", "tasks", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(dir, "brief.md"),
			"# Task "+id+": clean title\nBase: main @ "+base+"\n\n## Run config\nMode: session\nMethodology: dev\n\n## Stage owners\nImplement: executor\nPackage review: none\n\n## Done when\n- Behaviour: ok\n")
		testkit.Write(t, filepath.Join(dir, "report.json"), testkit.JsonLine(t, map[string]any{
			"task_id": id, "status": "success", "summary": "done",
			"decisions_made": []any{}, "deviations": []any{}, "shared_file_requests": []any{},
			"residual_risk": []any{}, "lessons": []any{},
		}))
		testkit.Write(t, filepath.Join(dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{
			OK: true, Head: head, Tree: wt, ReportSHA256: report.FileSum(filepath.Join(dir, "report.json")),
			CheckedAt: "2026-12-27T10:00:00Z",
		}))
		return dir
	}
	dirA := makeTask("SP-A", "a.txt")
	dirB := makeTask("SP-B", "b.txt")

	if got := mergeRefusal(main, ""); !strings.Contains(got, "run horde ship <task dir>") {
		t.Errorf("mergeRefusal empty task changed placeholder: %q", got)
	}
	mr := mergeRefusal(main, dirA)
	_, rest, ok := strings.Cut(mr, "run horde ship ")
	if !ok {
		t.Fatalf("missing horde ship in %q", mr)
	}
	arg, _, _ := strings.Cut(rest, " (")
	arg, _, _ = strings.Cut(arg, ";")
	if got := split(arg); len(got) != 1 || got[0] != dirA {
		t.Errorf("mergeRefusal split %q to %q, want [%q]", arg, got, dirA)
	}

	fake, bin := t.TempDir(), t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "gh"), "#!/bin/sh\n"+shipTasksFakeGH)
	t.Setenv("FAKE", fake)
	t.Setenv("ORIGIN", origin)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, errb bytes.Buffer
	if code := RunShip([]string{"--tasks", dirA, dirB}, &out, &errb); code != 0 {
		t.Fatalf("ship --tasks failed (%d): %s%s", code, out.String(), errb.String())
	}
	_, rest, ok = strings.Cut(out.String(), "run horde ship --tasks ")
	if !ok {
		t.Fatalf("missing ship --tasks hint in %q", out.String())
	}
	args, _, _ := strings.Cut(rest, " --review")
	if got := split(args); len(got) != 3 || got[0] != dirA || got[1] != dirB {
		t.Errorf("ship --tasks split %q to %q, want [%q %q <pr>]", args, got, dirA, dirB)
	}
}
