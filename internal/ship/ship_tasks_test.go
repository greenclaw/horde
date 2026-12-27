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

// Case 1 (#34): Ctrl-C (signal) while gh pr create runs and fails exits 130 with "interrupted" and deletes the pushed integration branch.
func TestShipTasksSignalDuringPRCreateFailureExits130AndDeletesBranch(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_KILL_FAIL", strconv.Itoa(os.Getpid()))

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 130 {
		t.Errorf("exit = %d, want 130\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "interrupted") || !strings.Contains(stderr, "was pushed and deleted again; no pull request was listed") {
		t.Errorf("stderr = %q, want interrupted + deleted + none listed message", stderr)
	}
	if strings.Contains(stderr, "is pushed but the pull request was not opened") {
		t.Errorf("stderr should not report exit-1 push error on signal: %q", stderr)
	}
	if got := r.originRef("refs/heads/integration/*"); got != "" {
		t.Errorf("integration branch left on origin: %s", got)
	}
	if got := testkit.Git(t, r.main, "branch", "--list", "integration/*"); got != "" {
		t.Errorf("local integration branch left: %s", got)
	}
	if list := testkit.Git(t, r.main, "worktree", "list"); len(strings.Split(list, "\n")) != 4 {
		t.Errorf("want 4 worktrees:\n%s", list)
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
	if !strings.Contains(stderr, "interrupted") || !strings.Contains(stderr, "whether a pull request was opened is unknown") {
		t.Errorf("stderr = %q, want unknown PR status message", stderr)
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

func TestShipTasksPRCreateFailAfterOpenReturnsPR(t *testing.T) {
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
}

func TestShipTasksPRCreateAndOpenPRBothFailNamesBoth(t *testing.T) {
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
	wantNext := "check " + branch + " on GitHub before building again: if a pull request is listed, review it and run horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head
	if strings.Contains(stderr, "do not build again") || strings.Contains(stderr, "once GitHub lists it") {
		t.Fatalf("stderr assumed a pull request exists when openPR failed:\n%s", stderr)
	}
	for _, want := range []string{branch, "EOF", "network error", wantNext} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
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

func TestShipTasksPRLagRetriesThenSucceeds(t *testing.T) {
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
}

func TestShipTasksPRLagExhaustedTellsNotToBuildAgain(t *testing.T) {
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
	if strings.Contains(stderr, "run the command again") {
		t.Fatalf("stderr told user to run the command again:\n%s", stderr)
	}
	wantCmd := "horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head
	for _, want := range []string{branch, "do not build again", wantCmd} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if *sleeps == 0 {
		t.Fatalf("expected retries with wait before giving up, got 0 sleeps")
	}
}

func TestShipOpenPRLagKeepsWords(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a := r.task("A", "a1.txt", "a\n")
	t.Setenv("FAKE_PR_LIST_LAG_AFTER_CREATE", "always")
	sleeps := noShipSleep(t)

	code, stdout, stderr := runShip(a.dir)
	want := "GitHub lists no open pull request for task/A after creating it; run the command again"
	if code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1 containing %q)", code, stdout, stderr, want)
	}
	if *sleeps == 0 {
		t.Fatalf("expected retries with wait before giving up, got 0 sleeps")
	}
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

func TestShipTasksPRListErrorAfterCreateRetriesAndGuides(t *testing.T) {
	t.Run("exhausted", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		t.Setenv("FAKE_PR_LIST_FAIL_AFTER_CREATE", "1")
		sleeps := noShipSleep(t)

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 1 {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
		}
		branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
		head := r.originRef("refs/heads/" + branch)
		wantCmd := "horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head
		for _, want := range []string{branch, "network error", "do not build again", wantCmd} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if *sleeps != openPRRetries {
			t.Fatalf("sleeps=%d, want %d", *sleeps, openPRRetries)
		}
	})

	t.Run("transient then succeeds", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		ghOverride := "if [ \"$1 $2\" = \"pr list\" ] && [ -e \"$FAKE/create_ran\" ] && [ ! -e \"$FAKE/list_failed_once\" ]; then\n" +
			"  : > \"$FAKE/list_failed_once\"; echo 'network error' >&2; exit 1\n" +
			"fi\n" + shipTasksFakeGH
		testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)
		sleeps := noShipSleep(t)

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 0 || !strings.Contains(stdout, "integration pull request pr:#7 at ") {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 0 with integration pull request pr:#7)", code, stdout, stderr)
		}
		if *sleeps != 1 {
			t.Fatalf("sleeps=%d, want 1", *sleeps)
		}
	})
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
	wantCmd := "horde ship --tasks " + a.dir + " " + b.dir + " <pr> --review <file> --head " + head
	for _, want := range []string{"interrupted", branch, "its pull request was created", "do not build again", wantCmd} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "unknown") {
		t.Fatalf("stderr called created PR status unknown:\n%s", stderr)
	}
	if strings.Contains(stderr, "was pushed and deleted again") {
		t.Fatalf("stderr claimed branch was deleted:\n%s", stderr)
	}
	if got := r.originRef("refs/heads/" + branch); got == "" {
		t.Fatalf("integration branch %s was deleted from origin", branch)
	}
}

func TestShipOpenCreateFailWithMergedPRDoesNotSayNothingWasRun(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a := r.task("A", "a1.txt", "a\n")
	t.Setenv("FAKE_CREATE_FAIL_AFTER_OPEN", "1")
	ghOverride := strings.Replace(shipTasksFakeGH,
		`printf '%s' "$head" > "$FAKE/pr$n.branch"`,
		`printf '%s' "$head" > "$FAKE/pr$n.branch"; echo MERGED > "$FAKE/pr$n.state"`,
		1,
	)
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

	code, stdout, stderr := runShip(a.dir)
	if code != 1 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
	}
	if strings.Contains(stdout, "not accepted, nothing was run") {
		t.Fatalf("stdout falsely said nothing was run after push:\n%s", stdout)
	}
	if strings.Contains(stderr, "failed too") {
		t.Fatalf("stderr falsely said openPR failed when it returned mergedPR:\n%s", stderr)
	}
	for _, want := range []string{"task/A", "EOF", "already merged as pr:#7", "run horde ship " + a.dir + " 7"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestShipOpenCreatedPRAlreadyMergedNamesCommand(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a := r.task("A", "a1.txt", "a\n")
	ghOverride := strings.Replace(shipTasksFakeGH,
		`printf '%s' "$head" > "$FAKE/pr$n.branch"`,
		`printf '%s' "$head" > "$FAKE/pr$n.branch"; echo MERGED > "$FAKE/pr$n.state"`,
		1,
	)
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

	code, stdout, stderr := runShip(a.dir)
	if code != 1 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
	}
	if strings.Contains(stdout, "not accepted, nothing was run") {
		t.Fatalf("stdout falsely said nothing was run after push:\n%s", stdout)
	}
	for _, want := range []string{"pr:#7", "already merged", "run horde ship " + a.dir + " 7"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

func TestShipTasksSignalWithMergedPRNamesPRNumber(t *testing.T) {
	t.Run("after failed create", func(t *testing.T) {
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
		if code != 1 {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
		}
		branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
		head := r.originRef("refs/heads/" + branch)
		if strings.Contains(stderr, "unknown") {
			t.Fatalf("stderr contradicted known merged PR:\n%s", stderr)
		}
		wantCmd := "horde ship --tasks " + a.dir + " " + b.dir + " 7 --review <file> --head " + head
		for _, want := range []string{"pr:#7", "already merged", "do not build again", wantCmd} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if head == "" {
			t.Fatalf("integration branch %s was deleted from origin", branch)
		}
	})

	t.Run("after create succeeded", func(t *testing.T) {
		r := newShipTasksRig(t, "echo DONE")
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		ghOverride := strings.Replace(shipTasksFakeGH,
			`printf '%s' "$head" > "$FAKE/pr$n.branch"`,
			`printf '%s' "$head" > "$FAKE/pr$n.branch"; echo MERGED > "$FAKE/pr$n.state"`,
			1,
		)
		ghOverride = "if [ \"$1 $2\" = \"pr list\" ] && [ -e \"$FAKE/create_ran\" ]; then\n" +
			"  kill -TERM " + strconv.Itoa(os.Getpid()) + "\n" +
			"fi\n" + ghOverride
		testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

		code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
		if code != 1 {
			t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
		}
		branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
		head := r.originRef("refs/heads/" + branch)
		if strings.Contains(stderr, "could not list") || strings.Contains(stderr, "unknown") {
			t.Fatalf("stderr contradicted known merged PR:\n%s", stderr)
		}
		wantCmd := "horde ship --tasks " + a.dir + " " + b.dir + " 7 --review <file> --head " + head
		for _, want := range []string{"pr:#7", "already merged", "do not build again", wantCmd} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if head == "" {
			t.Fatalf("integration branch %s was deleted from origin", branch)
		}
	})
}

func TestShipTasksSignalDuringPostCreateFailOpenPR(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_CREATE_FAIL_AFTER_OPEN", "1")
	ghOverride := "if [ \"$1 $2\" = \"pr list\" ] && [ -e \"$FAKE/create_ran\" ]; then\n" +
		"  kill -TERM " + strconv.Itoa(os.Getpid()) + "; exit 1\n" +
		"fi\n" + shipTasksFakeGH
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 130 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 130)", code, stdout, stderr)
	}
	branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
	for _, want := range []string{"interrupted", branch, "whether a pull request was opened is unknown"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if got := r.originRef("refs/heads/" + branch); got == "" {
		t.Fatalf("integration branch %s was deleted from origin", branch)
	}
}

func TestShipTasksCreateFailNoPRListedSaysCheckBeforeBuildingAgain(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	ghOverride := "if [ \"$1 $2\" = \"pr create\" ]; then\n" +
		"  : > \"$FAKE/create_ran\"; echo 'Post \"https://api.github.com/graphql\": EOF' >&2; exit 1\n" +
		"fi\n" + shipTasksFakeGH
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 1 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
	}
	branch := strings.TrimPrefix(testkit.Git(t, r.origin, "for-each-ref", "--format=%(refname)", "refs/heads/integration/"), "refs/heads/")
	if strings.Contains(stderr, "was not opened") {
		t.Fatalf("stderr stated as fact that PR was not opened:\n%s", stderr)
	}
	want := "GitHub lists no open pull request yet, check " + branch + " before building again"
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr missing %q:\n%s", want, stderr)
	}
}

func TestShipTasksCreatedPRAlreadyMergedNamesPRNumber(t *testing.T) {
	r := newShipTasksRig(t, "echo DONE")
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	ghOverride := strings.Replace(shipTasksFakeGH,
		`printf '%s' "$head" > "$FAKE/pr$n.branch"`,
		`printf '%s' "$head" > "$FAKE/pr$n.branch"; echo MERGED > "$FAKE/pr$n.state"`,
		1,
	)
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+ghOverride)

	code, stdout, stderr := runShip("--tasks", a.dir, b.dir)
	if code != 1 {
		t.Fatalf("exit=%d stdout=%q stderr=%q (want exit 1)", code, stdout, stderr)
	}
	branch := strings.TrimSpace(testkit.Read(t, filepath.Join(r.fake, "pr7.branch")))
	head := r.originRef("refs/heads/" + branch)
	if strings.Contains(stderr, "could not list") {
		t.Fatalf("stderr falsely said could not list:\n%s", stderr)
	}
	wantCmd := "horde ship --tasks " + a.dir + " " + b.dir + " 7 --review <file> --head " + head
	for _, want := range []string{"pr:#7", "already merged", "do not build again", wantCmd} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
}
