package horde

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// queueRig is a main checkout with a bare origin and a fake gh, agent-deck and tmux. The fake gh keeps its pull
// requests in $FAKE and mirrors each head to refs/pull/<n>/head in origin, as GitHub does.
type queueRig struct {
	t                  *testing.T
	main, origin, fake string
	start              string
}

const queueGH = ghHintSh + `echo "gh $*" >> "$FAKE/log"
[ -z "$FAKE_GH_NOJSON" ] || case "$*" in $FAKE_GH_NOJSON) echo "not json"; exit 0 ;; esac
arg() { want="$1"; shift; while [ $# -gt 1 ]; do [ "$1" = "$want" ] && { printf '%s' "$2"; return; }; shift; done; }
og() { git --git-dir="$ORIGIN" "$@"; }
case "$1 $2" in
"pr list") head=$(arg --head "$@")
  for f in "$FAKE"/pr*.branch; do
    [ -e "$f" ] && [ "$(cat "$f")" = "$head" ] || continue
    n=$(basename "$f" .branch | cut -c3-)
    echo "[{\"number\":$n,\"state\":\"$(cat "$FAKE/pr$n.state" 2>/dev/null || echo OPEN)\",\"baseRefName\":\"$(cat "$FAKE/pr$n.base")\",\"isCrossRepository\":false}]"; exit 0
  done
  echo '[]' ;;
"pr create") [ -z "$FAKE_KILL" ] || kill -TERM "$FAKE_KILL"
  head=$(arg --head "$@"); n=7; while [ -e "$FAKE/pr$n.branch" ]; do n=$((n+1)); done
  printf '%s' "$head" > "$FAKE/pr$n.branch"; arg --base "$@" > "$FAKE/pr$n.base"
  arg --title "$@" > "$FAKE/pr$n.title"; arg --body "$@" > "$FAKE/pr$n.body"
  og update-ref "refs/pull/$n/head" "refs/heads/$head"
  echo "https://example.invalid/pull/$n" ;;
"pr view") n=$3; br=$(cat "$FAKE/pr$n.branch")
  case "$5" in
  state) echo '{"state":"MERGED"}' ;;
  baseRefName*) echo "{\"baseRefName\":\"$(cat "$FAKE/pr$n.base")\",\"isCrossRepository\":$FAKE_CROSS}" ;;
  *) oid=$(og rev-parse -q --verify "refs/heads/$br" || og rev-parse "refs/pull/$n/head")
    [ -n "$FAKE_PULL_LAG" ] || og update-ref "refs/pull/$n/head" "$oid"
    echo "{\"headRefOid\":\"$oid\",\"headRefName\":\"$br\",\"isCrossRepository\":false}" ;;
  esac ;;
esac
`

func newQueueRig(t *testing.T, shipCmd string, extraProfile ...string) *queueRig {
	t.Helper()
	mainDir, _ := testkit.Repo(t)
	r := &queueRig{t: t, main: mainDir, origin: filepath.Join(t.TempDir(), "origin.git"), fake: t.TempDir()}
	testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), ".horde/\n.worktrees/\n")
	r.start = testkit.Git(t, mainDir, "rev-parse", "HEAD")
	testkit.Git(t, mainDir, "init", "-q", "--bare", "-b", "main", r.origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", r.origin)
	testkit.Git(t, mainDir, "push", "-q", "origin", "main")
	if err := os.MkdirAll(filepath.Join(mainDir, ".horde", "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.profile(shipCmd, extraProfile...)
	bin := t.TempDir()
	for name, script := range map[string]string{"gh": queueGH, "agent-deck": "if [ \"$1 $2\" = \"profile list\" ]; then echo '" + testkit.DeckProfiles + "'; else echo '[]'; fi\n", "tmux": "true\n"} {
		path := filepath.Join(bin, name)
		testkit.Write(t, path, "#!/bin/sh\n"+script)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE", r.fake)
	t.Setenv("ORIGIN", r.origin)
	t.Setenv("FAKE_CROSS", "false")
	t.Setenv("FAKE_PULL_LAG", "")
	t.Setenv("FAKE_KILL", "")
	t.Setenv("FAKE_GH_NOJSON", "") // a glob: a gh call whose arguments match it answers "not json"
	t.Setenv("GH_HINT", ghHint)
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.invalid")
	}
	old := ship.PrHead
	ship.PrHead = realPRHead
	t.Cleanup(func() { ship.PrHead = old })
	return r
}

func (r *queueRig) profile(shipCmd string, extra ...string) {
	testkit.Write(r.t, filepath.Join(r.main, ".horde", "profile.md"), shipLabel+shipCmd+"\n"+strings.Join(extra, "\n")+"\n")
}

// queueShip is a ship command that records each run and succeeds.
const queueShip = `echo "run {pr} $HORDE_PR_HEAD" >> "$FAKE/ran"; echo DONE`

func (r *queueRig) ran() int {
	b, _ := os.ReadFile(filepath.Join(r.fake, "ran"))
	return strings.Count(string(b), "run")
}

type queueTask struct{ id, dir, tree, head string }

// task is an accepted task with one commit on task/<id> that writes file.
func (r *queueRig) task(id, file, content string) queueTask {
	r.t.Helper()
	return r.taskOn(id, file, content, "main", r.start)
}

// taskOn is task with the brief's Base line "Base: <base> @ <sha>", the task branch starting at sha.
func (r *queueRig) taskOn(id, file, content, base, sha string) queueTask {
	r.t.Helper()
	q := queueTask{id: id, dir: filepath.Join(r.main, ".horde", "tasks", id), tree: filepath.Join(r.main, ".worktrees", id)}
	testkit.Git(r.t, r.main, "worktree", "add", "-q", q.tree, "-b", "task/"+id, sha)
	q.head = commitFiles(r.t, q.tree, map[string]string{file: content}, "work "+id)
	if err := os.MkdirAll(q.dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	brief := strings.NewReplacer("`", "\x60", "@BASE@", base, "@SHA@", sha, "@MODE@", "session", "# Task T1: x", "# Task "+id+": title of "+id).Replace(doneBrief)
	testkit.Write(r.t, filepath.Join(q.dir, "brief.md"), brief)
	rep := goodReport()
	rep["task_id"], rep["summary"] = id, "summary of "+id
	writeReport(r.t, q.dir, rep)
	stopCheckWith(r.t, q.dir, `"head": "`+q.head+`", "dirty": false, "tree": "`+q.tree+`"`)
	return q
}

// originRef is the sha origin holds for ref, "" when it has none.
func (r *queueRig) originRef(ref string) string {
	return testkit.Git(r.t, r.origin, "for-each-ref", "--format=%(objectname)", ref)
}

// noTrace: no local integration branch and only the worktrees of the rig and its tasks.
func (r *queueRig) noTrace(worktrees int) {
	r.t.Helper()
	if got := testkit.Git(r.t, r.main, "branch", "--list", "integration/*"); got != "" {
		r.t.Errorf("local integration branch left: %s", got)
	}
	if list := testkit.Git(r.t, r.main, "worktree", "list"); len(strings.Split(list, "\n")) != worktrees {
		r.t.Errorf("want %d worktrees:\n%s", worktrees, list)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestShipWithoutNumberPushesOpensAndShips(t *testing.T) {
	r := newQueueRig(t, "echo BOOM; exit 2")
	a := r.task("A", "a1.txt", "a\n")
	code, out := horde(t, "ship", a.dir)
	if code != 2 {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.originRef("refs/heads/task/A"); got != a.head {
		t.Errorf("origin has %q, want %s", got, a.head)
	}
	for file, want := range map[string]string{"pr7.title": "title of A", "pr7.body": "summary of A\n\nTask: A", "pr7.base": "main"} {
		if got := testkit.Read(t, filepath.Join(r.fake, file)); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}

	r.profile(queueShip) // the second call reuses the open pull request
	code, out = horde(t, "ship", a.dir)
	if code != 0 || lastOf(out) != "DONE" || r.ran() != 1 {
		t.Fatalf("%d %s", code, out)
	}
	if exists(filepath.Join(r.fake, "pr8.branch")) {
		t.Error("a second pull request was opened")
	}
	if m := readShip(t, filepath.Join(a.dir, "ship.json")); m["ok"] != true || m["pr"] != float64(7) || m["pr_head"] != a.head {
		t.Errorf("%v", m)
	}
	if exists(a.tree) {
		t.Error("no cleanup after DONE")
	}
}

// a ship that failed after the merge: the branch's pull request is merged and its branch deleted
func TestShipWithoutNumberRefusesAMergedPullRequest(t *testing.T) {
	r := newQueueRig(t, "echo BOOM; exit 2")
	a := r.task("A", "a1.txt", "a\n")
	if code, out := horde(t, "ship", a.dir); code != 2 {
		t.Fatalf("%d %s", code, out)
	}
	testkit.Write(t, filepath.Join(r.fake, "pr7.state"), "MERGED")
	testkit.Git(t, r.origin, "update-ref", "-d", "refs/heads/task/A")
	code, out := horde(t, "ship", a.dir)
	if code != 1 || !strings.Contains(out, "already merged as pr:#7; run horde ship "+a.dir+" 7") {
		t.Errorf("%d %s", code, out)
	}
	if r.originRef("refs/heads/task/A") != "" {
		t.Error("the merged branch was pushed again")
	}
}

func TestShipWithoutNumberRefusesBeforeThePush(t *testing.T) {
	r := newQueueRig(t, queueShip, "Post-accept paths: docs/**")
	a := r.task("A", "a1.txt", "a\n")
	testkit.SetPackageReview(t, a.dir, "lead (fresh reviewer)")
	code, out := horde(t, "ship", a.dir)
	if code != 1 || !strings.Contains(out, "task A") || !strings.Contains(out, "no reviewer review recorded") {
		t.Errorf("%d %s", code, out)
	}
	testkit.SetPackageReview(t, a.dir, "none")
	commitFiles(t, a.tree, map[string]string{"code.go": "package x\n"}, "late")
	code, out = horde(t, "ship", a.dir)
	if code != 1 || !strings.Contains(out, "code.go is outside Post-accept paths") {
		t.Errorf("%d %s", code, out)
	}
	if r.originRef("refs/heads/task/A") != "" || r.ran() != 0 {
		t.Error("something was pushed or run")
	}
}

func TestShipTasksBuildsOnePullRequestAndRunsNothing(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	code, out := horde(t, "ship", "--tasks", a.dir, b.dir)
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	branch := testkit.Read(t, filepath.Join(r.fake, "pr7.branch"))
	head := r.originRef("refs/heads/" + branch)
	if !strings.HasPrefix(branch, "integration/") || head == "" {
		t.Fatalf("branch %q head %q", branch, head)
	}
	want := "integration pull request pr:#7 at " + head + ": review it, then run horde ship --tasks " + a.dir + " " + b.dir + " 7 --review <file> --head " + head
	if !strings.Contains(out, want) {
		t.Errorf("want %q in\n%s", want, out)
	}
	merges := strings.Split(testkit.Git(t, r.origin, "log", "--first-parent", "--reverse", "--format=%P", r.start+".."+head), "\n")
	if len(merges) != 2 || !strings.HasSuffix(merges[0], " "+a.head) || !strings.HasSuffix(merges[1], " "+b.head) {
		t.Errorf("merge parents %q", merges)
	}
	if got := testkit.Read(t, filepath.Join(r.fake, "pr7.body")); got != "- A: title of A\n- B: title of B" {
		t.Errorf("body %q", got)
	}
	if r.ran() != 0 || exists(filepath.Join(a.dir, "ship.json")) {
		t.Error("something shipped")
	}
	if got := testkit.Git(t, r.main, "rev-parse", "HEAD"); got != r.start {
		t.Errorf("the main checkout moved to %s", got)
	}
	r.noTrace(4)
}

func TestShipTasksConflictLeavesNothing(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "same.txt", "a\n"), r.task("B", "same.txt", "b\n")
	code, out := horde(t, "ship", "--tasks", a.dir, b.dir)
	if code != 1 || !strings.Contains(out, "CONFLICT B: same.txt\n") || !strings.Contains(out, "build the integration branch by hand") {
		t.Errorf("%d %s", code, out)
	}
	if got := r.originRef("refs/heads/integration/*"); got != "" || exists(filepath.Join(r.fake, "pr7.branch")) {
		t.Errorf("pushed %q or opened a pull request", got)
	}
	r.noTrace(4)
}

// a failing post-checkout hook makes `git worktree add` fail after it made the branch and the tree
func TestShipTasksFailedWorktreeAddLeavesNothing(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	hooks := t.TempDir()
	testkit.Write(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(hooks, "post-checkout"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, r.main, "config", "core.hooksPath", hooks)
	if code, out := horde(t, "ship", "--tasks", a.dir, b.dir); code != 1 || r.originRef("refs/heads/integration/*") != "" {
		t.Errorf("%d %s", code, out)
	}
	r.noTrace(4)
}

// a SIGINT during the merges stops the build after the running step; the deferred removal still runs
func TestShipTasksInterruptLeavesNothing(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	hooks := t.TempDir()
	testkit.Write(t, filepath.Join(hooks, "prepare-commit-msg"), "#!/bin/sh\nkill -INT "+strconv.Itoa(os.Getpid())+"\n")
	if err := os.Chmod(filepath.Join(hooks, "prepare-commit-msg"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, r.main, "config", "core.hooksPath", hooks)
	code, out := horde(t, "ship", "--tasks", a.dir, b.dir)
	if code != 130 || !strings.Contains(out, "interrupted") || r.originRef("refs/heads/integration/*") != "" || exists(filepath.Join(r.fake, "pr7.branch")) {
		t.Errorf("%d %s", code, out)
	}
	r.noTrace(4)
}

// signalHook makes git run hook, which sends SIGTERM to this process and exits with code
func signalHook(t *testing.T, r *queueRig, hook, code string) {
	t.Helper()
	hooks := t.TempDir()
	testkit.Write(t, filepath.Join(hooks, hook), "#!/bin/sh\nkill -TERM "+strconv.Itoa(os.Getpid())+"\nexit "+code+"\n")
	if err := os.Chmod(filepath.Join(hooks, hook), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, r.main, "config", "core.hooksPath", hooks)
}

func TestShipTasksSignalAtEveryStepLeavesNothing(t *testing.T) {
	// the worktree add and the push; exit 1: the step failed too, as when Ctrl-C kills the git child
	for _, c := range [][2]string{{"post-checkout", "0"}, {"post-checkout", "1"}, {"pre-push", "0"}, {"pre-push", "1"}} {
		r := newQueueRig(t, queueShip)
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		signalHook(t, r, c[0], c[1])
		code, out := horde(t, "ship", "--tasks", a.dir, b.dir)
		if code != 130 || !strings.Contains(out, "interrupted") || r.originRef("refs/heads/integration/*") != "" || exists(filepath.Join(r.fake, "pr7.branch")) {
			t.Errorf("%v: %d %s", c, code, out)
		}
		r.noTrace(4)
	}
}

// once the pull request is open, the PR line is the result: a late signal changes nothing
func TestShipTasksSignalAfterThePullRequestIsTheResult(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	t.Setenv("FAKE_KILL", strconv.Itoa(os.Getpid()))
	code, out := horde(t, "ship", "--tasks", a.dir, b.dir)
	if code != 0 || !strings.Contains(out, "integration pull request pr:#7 at ") || strings.Contains(out, "interrupted") {
		t.Errorf("%d %s", code, out)
	}
	r.noTrace(4)
}

// the build removes only its own worktree registration: a peer whose directory is missing keeps its entry
func TestShipTasksKeepsAPeerWorktreeEntry(t *testing.T) {
	for _, failAdd := range []bool{false, true} {
		r := newQueueRig(t, queueShip)
		a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
		peer := filepath.Join(r.main, ".worktrees", "peer")
		testkit.Git(t, r.main, "worktree", "add", "-q", peer, "-b", "peer")
		if err := os.Rename(peer, peer+".away"); err != nil {
			t.Fatal(err)
		}
		if failAdd {
			hooks := t.TempDir()
			testkit.Write(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\nexit 1\n")
			if err := os.Chmod(filepath.Join(hooks, "post-checkout"), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Git(t, r.main, "config", "core.hooksPath", hooks)
		}
		horde(t, "ship", "--tasks", a.dir, b.dir)
		if !strings.Contains(testkit.Git(t, r.main, "worktree", "list"), peer) {
			t.Errorf("failed add %v: the peer's entry was pruned", failAdd)
		}
		r.noTrace(5)
	}
}

func TestShipTasksRefusesOverlappingTasks(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a := r.task("A", "a1.txt", "a\n")
	b := r.task("B", "b1.txt", "b\n")
	testkit.Git(t, b.tree, "reset", "-q", "--hard", a.head) // B was branched from A
	b.head = commitFiles(t, b.tree, map[string]string{"b1.txt": "b\n"}, "work B")
	stopCheckWith(t, b.dir, `"head": "`+b.head+`", "dirty": false, "tree": "`+b.tree+`"`)
	code, out := horde(t, "ship", "--tasks", a.dir, b.dir)
	if code != 1 || !strings.Contains(out, "task A: its tip "+a.head+" is already in the tip of task B") {
		t.Errorf("%d %s", code, out)
	}
	if exists(filepath.Join(r.main, ".git", "FETCH_HEAD")) {
		t.Error("fetched before the refusal")
	}
	if r.originRef("refs/heads/integration/*") != "" {
		t.Error("pushed")
	}
	r.noTrace(4)
}

func TestShipNumbersAndRepeatedFlagsAreUsageErrors(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	cwd := t.TempDir()
	if err := os.Mkdir(filepath.Join(cwd, "7"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd) // a directory named 7 does not turn the number into a task
	for _, args := range [][]string{
		{"7"}, {"--keep", "7"}, {"--tasks", a.dir, b.dir, "7"},
		{"--tasks", a.dir, b.dir, "7", "--review", "f", "--review", "g", "--head", a.head},
		{"--tasks", a.dir, b.dir, "7", "--review", "f", "--head", a.head, "--head", b.head},
	} {
		if code, out := horde(t, append([]string{"ship"}, args...)...); code != 64 {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
	if r.ran() != 0 || r.originRef("refs/heads/task/A") != "" {
		t.Error("something ran or was pushed")
	}
}

func TestShipTasksRefusals(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b := r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	for name, args := range map[string][]string{
		"one task":     {a.dir},
		"no review":    {a.dir, b.dir, "7", "--head", a.head},
		"no head":      {a.dir, b.dir, "7", "--review", "f"},
		"no number":    {a.dir, b.dir, "--review", "f", "--head", a.head},
		"number alone": {a.dir, b.dir, "7"},
		"unknown flag": {a.dir, b.dir, "--force"},
	} {
		if code, out := horde(t, append([]string{"ship", "--tasks"}, args...)...); code != 64 {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	if code, out := horde(t, "ship", "--tasks", a.dir, a.dir); code != 1 || !strings.Contains(out, "task A is given twice") {
		t.Errorf("%d %s", code, out)
	}
	brief := testkit.Read(t, filepath.Join(b.dir, "brief.md"))
	testkit.Write(t, filepath.Join(b.dir, "brief.md"), strings.Replace(brief, "Base: main", "Base: dev", 1))
	testkit.Git(t, r.main, "push", "-q", "origin", r.start+":refs/heads/dev") // a dev gone from origin and merged would be main
	if code, out := horde(t, "ship", "--tasks", a.dir, b.dir); code != 1 || !strings.Contains(out, "task B: its base is dev") {
		t.Errorf("%d %s", code, out)
	}
	testkit.Write(t, filepath.Join(b.dir, "brief.md"), brief)
	testkit.Git(t, r.main, "push", "-q", "origin", b.head+":refs/heads/main")
	if code, out := horde(t, "ship", "--tasks", a.dir, b.dir); code != 1 || !strings.Contains(out, "task B: its tip "+b.head+" is already in origin/main") {
		t.Errorf("%d %s", code, out)
	}
	if got := r.originRef("refs/heads/integration/*"); got != "" {
		t.Errorf("pushed %q", got)
	}
}

// built is two tasks in an open integration pull request #7, and a review of it.
func built(t *testing.T, r *queueRig) (a, b queueTask, head, review string) {
	t.Helper()
	a, b = r.task("A", "a1.txt", "a\n"), r.task("B", "b1.txt", "b\n")
	if code, out := horde(t, "ship", "--tasks", a.dir, b.dir); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	return a, b, r.originRef("refs/pull/7/head"), testkit.ReviewFile(t, "the two do not collide\n")
}

func shipBoth(t *testing.T, a, b queueTask, head, review string, pre ...string) (int, string) {
	t.Helper()
	args := append(append([]string{"ship"}, pre...), "--tasks", a.dir, b.dir, "7", "--review", review, "--head", head)
	return horde(t, args...)
}

func TestShipTasksShipsAndRecordsEveryTask(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b, head, review := built(t, r)
	code, out := shipBoth(t, a, b, head[:7], review)
	if code != 0 || lastOf(out) != "DONE" || r.ran() != 1 {
		t.Fatalf("%d ran %d\n%s", code, r.ran(), out)
	}
	if got := testkit.Read(t, filepath.Join(r.fake, "ran")); got != "run 7 "+head+"\n" {
		t.Errorf("ran %q", got)
	}
	for _, q := range []queueTask{a, b} {
		m := readShip(t, filepath.Join(q.dir, "ship.json"))
		ids, _ := m["tasks"].([]any)
		if m["ok"] != true || m["pr"] != float64(7) || m["pr_head"] != head || m["tip"] != q.head || len(ids) != 2 || ids[0] != "A" || ids[1] != "B" {
			t.Errorf("%s: %v", q.id, m)
		}
		if exists(q.tree) || testkit.Git(t, r.main, "branch", "--list", "task/"+q.id) != "" {
			t.Errorf("%s: not cleaned up\n%s", q.id, out)
		}
	}
	dir := filepath.Join(r.main, ".horde", "integrations", "7")
	row := testkit.Read(t, filepath.Join(dir, "reviews.jsonl"))
	if !strings.Contains(row, `"head":"`+head+`"`) || !strings.Contains(row, `"sha256":"`+report.FileSum(review)+`"`) {
		t.Errorf("row %s", row)
	}
	copies, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	if len(copies) != 1 || testkit.Read(t, copies[0]) != testkit.Read(t, review) || !strings.Contains(row, filepath.Base(copies[0])) {
		t.Errorf("copies %v, row %s", copies, row)
	}
}

func TestShipTasksKeepSkipsTheCleanup(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b, head, review := built(t, r)
	code, out := shipBoth(t, a, b, head, review, "--keep")
	if code != 0 || lastOf(out) != "DONE" || !exists(a.tree) || !exists(b.tree) || !strings.Contains(out, "horde done "+b.dir) {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestShipTasksShipRefusesAndRunsNothing(t *testing.T) {
	r := newQueueRig(t, queueShip, "Post-accept paths: docs/**")
	a, b, head, review := built(t, r)
	refused := func(name, want string, code int, out string) {
		t.Helper()
		if code != 1 || !strings.Contains(out, want) {
			t.Errorf("%s: want %q, got %d %s", name, want, code, out)
		}
		if r.ran() != 0 || exists(filepath.Join(a.dir, "ship.json")) || exists(filepath.Join(r.main, ".horde", "integrations")) {
			t.Errorf("%s: something ran or was recorded\n%s", name, out)
		}
	}
	code, out := shipBoth(t, a, b, strings.Repeat("a", 40), review)
	refused("wrong head", "does not match", code, out)
	testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "dev")
	code, out = shipBoth(t, a, b, head, review)
	refused("another base", "pull request pr:#7 targets dev, not main", code, out)
	testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "main")
	t.Setenv("FAKE_CROSS", "true")
	code, out = shipBoth(t, a, b, head, review)
	refused("from a fork", "pull request pr:#7 comes from another repository", code, out)
	t.Setenv("FAKE_CROSS", "false")
	code, out = shipBoth(t, a, b, head[:6], review)
	refused("short head", "at least 7", code, out)
	code, out = shipBoth(t, a, b, head, testkit.ReviewFile(t, " \n\n"))
	refused("empty review", "is empty", code, out)
	code, out = shipBoth(t, a, b, head, filepath.Join(r.fake, "none.md"))
	refused("missing review", "cannot read the review file", code, out)

	c := r.task("C", "c1.txt", "c\n")
	code, out = shipBoth(t, a, c, head, review)
	refused("tip outside the pull request", "task C: its tip "+c.head+" is not in pull request pr:#7", code, out)

	testkit.SetPackageReview(t, b.dir, "lead (fresh reviewer)")
	_ = os.Remove(filepath.Join(r.main, ".git", "FETCH_HEAD"))
	code, out = shipBoth(t, a, b, head, review)
	refused("no review record", "task B: no reviewer review recorded", code, out)
	if exists(filepath.Join(r.main, ".git", "FETCH_HEAD")) {
		t.Error("fetched before the task gates")
	}
	testkit.SetPackageReview(t, b.dir, "none")

	docs := commitFiles(t, a.tree, map[string]string{"docs/a.md": "d\n"}, "docs")
	code, out = shipBoth(t, a, b, head, review)
	refused("post-accept commit that was not integrated", "task A: its tip "+docs+" is not in pull request pr:#7", code, out)
	commitFiles(t, a.tree, map[string]string{"late.go": "package x\n"}, "late")
	code, out = shipBoth(t, a, b, head, review)
	refused("commit after acceptance", "late.go is outside Post-accept paths", code, out)
}

func TestShipTasksRefusesALaggingPullRef(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b, head, review := built(t, r)
	branch := testkit.Read(t, filepath.Join(r.fake, "pr7.branch"))
	fixed := testkit.Git(t, r.main, "commit-tree", head+"^{tree}", "-p", head, "-m", "fix by hand")
	testkit.Git(t, r.main, "push", "-q", "origin", fixed+":refs/heads/"+branch)
	t.Setenv("FAKE_PULL_LAG", "1")
	code, out := shipBoth(t, a, b, fixed, review)
	if code != 1 || !strings.Contains(out, "refs/pull/7/head is at "+head+" but GitHub shows "+fixed+"; the pull ref lags") || r.ran() != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestShipTasksRerunAfterAFailureOnAMergedPR(t *testing.T) {
	// the command merges, deletes the head branch and fails; the second run succeeds
	r := newQueueRig(t, `br=$(cat "$FAKE/pr7.branch"); git --git-dir="$ORIGIN" update-ref refs/heads/main refs/pull/7/head; git --git-dir="$ORIGIN" update-ref -d "refs/heads/$br"; if [ -e "$FAKE/again" ]; then echo DONE; else : > "$FAKE/again"; echo BOOM; exit 2; fi`)
	a, b, head, review := built(t, r)
	code, out := shipBoth(t, a, b, head, review)
	if code != 2 {
		t.Fatalf("%d %s", code, out)
	}
	for _, q := range []queueTask{a, b} {
		if m := readShip(t, filepath.Join(q.dir, "ship.json")); m["ok"] != false || m["exit"] != float64(2) || m["pr"] != float64(7) {
			t.Errorf("%s: %v", q.id, m)
		}
		if !exists(q.tree) {
			t.Errorf("%s: cleaned up after a failure", q.id)
		}
	}
	// an earlier cleanup already took one task's worktree and branch
	testkit.Git(t, r.main, "worktree", "remove", a.tree)
	testkit.Git(t, r.main, "branch", "-D", "task/A")
	code, out = shipBoth(t, a, b, head, review)
	if code != 0 || lastOf(out) != "DONE" {
		t.Fatalf("%d %s", code, out)
	}
	for _, q := range []queueTask{a, b} {
		if m := readShip(t, filepath.Join(q.dir, "ship.json")); m["ok"] != true || m["tip"] != q.head {
			t.Errorf("%s: %v", q.id, m)
		}
	}
}

// One task cleaned up by its own ship names a record once; an integration ship once per task, kept or cleaned up.
func TestShipTasksNameOpenRecordsOncePerTask(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	r := newQueueRig(t, queueShip)
	memoryNote(t, r.main, "note.md", "pr:#7 is pending\n")
	a, b, head, review := built(t, r)
	for _, pre := range [][]string{{"--keep"}, nil} {
		code, out := shipBoth(t, a, b, head, review, pre...)
		if code != 0 || lastOf(out) != "DONE" || strings.Count(out, openHeader) != 2 {
			t.Errorf("%v: %d\n%s", pre, code, out)
		}
	}

	r = newQueueRig(t, queueShip)
	memoryNote(t, r.main, "note.md", "pr:#7 is pending\n")
	q := r.task("C", "c1.txt", "c\n")
	code, out := horde(t, "ship", q.dir)
	if code != 0 || exists(q.tree) || strings.Count(out, openHeader) != 1 {
		t.Errorf("%d tree left %v\n%s", code, exists(q.tree), out)
	}
}
