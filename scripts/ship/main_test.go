package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ghHint is the block gh 2.106 prints on stderr beside its answer when it runs under an agent (CLAUDECODE or
// AI_AGENT set), as seen 2026-12-09. The fake gh prints $GH_HINT before and after its answer on stdout and stderr both,
// so a parser that read either stream raw, or stdout past its JSON document, would take it as data.
const ghHint = "hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, use this instead of polling:\n    gh event listen --resource https://github.com/o/r/pull/7 --event com.github.pull_request.review.submitted.v1,com.github.pull_request.state.changed.v1\n  - It prints the first event as a JSON line on stdout and exits; run it again to wait for the next one.\n  - Add `--timeout` to stop waiting after a while, for example `--timeout 30m`; it then exits with status 8.\n  - Events carry no details; read the pull request to see what changed.\n  - It misses changes made before it starts, so read the pull request once it is running.\n  - See `gh event listen --help` for other event types.\n  - Event subscriptions are in preview and may not be enabled for your account."

// ghHintSh is the fake gh's first line: the hint block around everything the fake prints, also on a non-zero exit.
const ghHintSh = `[ -z "$GH_HINT" ] || { printf '%s\n' "$GH_HINT"; printf '%s\n' "$GH_HINT" >&2; trap 'printf "%s\n" "$GH_HINT"; printf "%s\n" "$GH_HINT" >&2' EXIT; }
`

const fakeGh = "#!/bin/sh\n" + ghHintSh + `echo "gh $*" >> "$FAKE_LOG"
case "$*" in
*"--json mergeable,mergeStateStatus"*)
  [ -n "$FAKE_VIEW_RC" ] && exit $FAKE_VIEW_RC
  n=$(cat "$FAKE_DIR/mn" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/mn"
  set -- $FAKE_MERGEABLE; [ $n -gt $# ] && n=$#; eval m=\${$n}
  s=CLEAN; [ "$m" = CONFLICTING ] && s=DIRTY
  case "$m" in FAIL) exit 1;; GARBAGE) echo "not json";; *) set -- $FAKE_VIEW_HEAD; i=$(cat "$FAKE_DIR/mn"); [ $i -gt $# ] && i=$#; eval h=\${$i}
    echo "{\"mergeable\":\"$m\",\"mergeStateStatus\":\"$s\",\"headRefOid\":\"$h\"}";; esac;;
"repo view"*) [ -n "$FAKE_REPO_FAIL" ] && exit 1; echo "${FAKE_REPO:-o/r}";;
*"--json state"*) [ -n "$FAKE_NET_FAIL" ] && exit 1
  if [ -n "$FAKE_STATE_SEQ" ]; then
    n=$(cat "$FAKE_DIR/sn" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/sn"
    set -- $FAKE_STATE_SEQ; [ $n -gt $# ] && n=$#; eval st=\${$n}
    case "$st" in FAIL) exit 1;; EMPTY) echo;; *) echo "$st";; esac
  else
    echo "$FAKE_STATE"
  fi;;
*"--json headRefOid"*)
  n=$(cat "$FAKE_DIR/hn" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/hn"
  set -- $FAKE_HEAD; [ $n -gt $# ] && n=$#; eval h=\${$n}; [ "$h" = FAIL ] && exit 1; echo "$h";;
*mergeCommit*) n=$(cat "$FAKE_DIR/shan" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/shan"
  [ "$n" -le "${FAKE_SHA_LATE:-0}" ] && { echo; exit 0; }; echo "$FAKE_SHA";;
"run list"*"--status completed"*) f="$FAKE_DIR/notes.$6"; [ -f "$f" ] || { echo "[]"; exit 0; }
  a=$(cat "$f"); [ "$a" = FAIL ] && { echo "HTTP 502" >&2; exit 1; }; echo "$a";;
"run list"*"--event pull_request"*) a=$FAKE_PR_RUN; [ "$a" = FAIL ] && { echo "HTTP 502" >&2; exit 1; }; echo "$a";;
"run list"*)
  n=$(cat "$FAKE_DIR/rn" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/rn"
  f="$FAKE_DIR/runs.$n"; [ -f "$f" ] || f="$FAKE_DIR/runs.last"
  a=$(cat "$f"); [ "$a" = FAIL ] && { echo "HTTP 404: workflow ci.yml not found" >&2; exit 1; }; echo "$a";;
"pr merge"*) [ -n "$FAKE_MERGE_OUT" ] && echo "$FAKE_MERGE_OUT"; [ -n "$FAKE_MERGE_ERR" ] && echo "$FAKE_MERGE_ERR" >&2; exit ${FAKE_MERGE_RC:-0};;
"release create"*) echo "$3 $7" >> "$FAKE_DIR/released"; exit ${FAKE_RELEASE_RC:-0};;
"api repos/o/r/actions/runs/"*"/jobs?filter=latest&per_page=100")
  id=${2#repos/o/r/actions/runs/}; f="$FAKE_DIR/jobs.${id%%/*}"; [ -f "$f" ] || { echo "HTTP 403: rate limit" >&2; exit 1; }; cat "$f";;
"pr checks"*)
  n=$(cat "$FAKE_DIR/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/n"
  f="$FAKE_DIR/checks.$n"; [ -f "$f" ] || f="$FAKE_DIR/checks.last"
  [ -f "$f.err" ] && cat "$f.err" >&2
  cat "$f"; [ -f "$f.rc" ] && exit $(cat "$f.rc"); exit 0;;
esac
`

const fakeGit = `#!/bin/sh
echo "git $*" >> "$FAKE_LOG"
while [ "$1" = -C ] || [ "$1" = -c ]; do shift 2; done
case "$1" in
rev-parse) case "$*" in *"--verify HEAD^{tree}"*) echo "$FAKE_TESTED_TREE";; *"--verify "*"^{tree}"*) echo "$FAKE_INSTALL_TREE";; *git-common-dir*) echo "$FAKE_ROOT/.git";; *--short*) echo "$FAKE_SHORT";; *"^{tree}"*) [ -z "$FAKE_PR_HEAD" ] && { echo "fatal: ambiguous argument" >&2; exit 128; }; printf '%s\n' "$FAKE_PR_HEAD" "$FAKE_MAIN_TREE" "$FAKE_PR_TREE";; *"origin/main^{commit}"*) [ -n "$FAKE_RESOLVE_ERR" ] && { echo "$FAKE_RESOLVE_ERR" >&2; exit 128; }; echo "$FAKE_MAIN";; *--verify*) eval last=\${$#}; name=${last%"^{commit}"}; name=${name#refs/tags/}
  for p in $FAKE_LOCAL_TAGS; do [ "${p%%=*}" = "$name" ] && { echo "${p#*=}"; exit 0; }; done; exit 1;; esac;;
ls-remote) [ -n "$FAKE_LSREMOTE_FAIL" ] && { echo "fatal: could not read from remote" >&2; exit 128; }
  for t in $(printf '%s\n' "$FAKE_TAGS"); do printf 'c-%s\trefs/tags/%s\n' "$t" "$t"; done
  for t in $FAKE_POINTS_AT; do printf '%s\trefs/tags/%s\n' "$FAKE_MAIN" "$t"; done
  for t in $FAKE_ANNOTATED; do printf '2222222222222222222222222222222222222222\trefs/tags/%s\n%s\trefs/tags/%s^{}\n' "$t" "$FAKE_MAIN" "$t"; done
  [ -f "$FAKE_DIR/released" ] && awk '{print $2"\trefs/tags/"$1}' "$FAKE_DIR/released"; exit 0;;
rev-list) [ -n "$FAKE_REVLIST_FAIL" ] && { echo "fatal: bad revision" >&2; exit 128; }; echo "${FAKE_NEW:-3}";;
fetch) n=$(cat "$FAKE_DIR/fetchn" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/fetchn"
  [ "$n" -ge "${FAKE_FETCH_FAIL_FROM:-999}" ] && { echo "${FAKE_FETCH_ERR:-fatal: unable to access origin}" >&2; exit 1; }
  case " $* " in *" -q "*) ;; *) [ -n "$FAKE_FETCH_ERR" ] && echo "$FAKE_FETCH_ERR" >&2;; esac # like git: no ref status line under -q
  exit ${FAKE_FETCH_RC:-0};;
merge-base) case "$*" in *"^1 "*) exit ${FAKE_HELD_RC:-0};; *"is-ancestor main "*) exit ${FAKE_FF_RC:-0};; *" main") exit ${FAKE_BEHIND_RC:-0};; *) exit ${FAKE_INMAIN_RC:-0};; esac;;
symbolic-ref) echo "${FAKE_BRANCH:-main}";;
status) printf '%s' "$FAKE_DIRTY";;
merge) case "$*" in *--no-ff*) [ -n "$FAKE_LOCAL_MERGE_RC" ] && echo "CONFLICT (content): Merge conflict in a.go"; exit ${FAKE_LOCAL_MERGE_RC:-0};; esac
  [ -n "$FAKE_FF_HANG" ] && exec sleep 30; [ -n "$FAKE_FF_ERR" ] && { echo "$FAKE_FF_ERR" >&2; exit 1; }; exit 0;;
worktree) case "$2" in add) [ -n "$FAKE_WT_FAIL" ] && exit 1; exit 0;; remove) [ -n "$FAKE_WT_FAIL" ] && exit 1; rm -rf "$4"; exit 0;; esac;;
diff) printf '%s' "$FAKE_DIFF";;
esac
`

const fakeMake = `#!/bin/sh
echo "make $*" >> "$FAKE_LOG"
[ -n "$FAKE_MAKE_QUEUE" ] && { echo "heavy: waiting, busy with: other tests" >&2; i=0
  while [ ! -e "$FAKE_DIR/free" ] && [ $i -lt 200 ]; do sleep 0.1; i=$((i+1)); done; [ -e "$FAKE_DIR/free" ] || exit 9; }
[ -n "$FAKE_MAKE_HANG" ] && { sleep 30 & echo $! > "$FAKE_DIR/child"; wait; }
[ -n "$FAKE_MAKE_LEAVES" ] && { sleep 30 & echo $! > "$FAKE_DIR/child"; }
case "$*" in *test-full) # FAKE_TEST_RC: the exit codes of successive runs, the last one repeats
  n=$(cat "$FAKE_DIR/tn" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_DIR/tn"
  set -- $FAKE_TEST_RC; [ $n -gt $# ] && n=$#; eval rc=\${$n}; [ "$rc" = 0 ] || echo "--- FAIL: TestX"; exit $rc;; esac
exit ${FAKE_MAKE_RC:-0}
`

const fakeHorde = `#!/bin/sh
echo "horde $*" >> "$FAKE_LOG"
case "$1" in version) echo "$FAKE_VERSION";; install) printf 'binary stays at:  x\nskill backup:      /b\nskill installed:   /s\nworkflow up to date: /w\n{"hooks": 1}\n'
  [ -n "$FAKE_HORDE_INSTALL_RC" ] && { echo "horde: no backup" >&2; exit "$FAKE_HORDE_INSTALL_RC"; }; exit 0;;
init) [ "$2" = --all ] && exit ${FAKE_ALL_RC:-0}; exit ${FAKE_INIT_RC:-0};; esac
`

// rig puts fake gh, git, make and horde first on PATH and a clock that only sleep advances.
type rig struct {
	t        *testing.T
	dir, log string
	now      time.Time
	sleeps   []time.Duration
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	home := filepath.Join(dir, "home")
	os.MkdirAll(bin, 0o755)
	os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755)
	for n, s := range map[string]string{"gh": fakeGh, "git": fakeGit, "make": fakeMake} {
		os.WriteFile(filepath.Join(bin, n), []byte(s), 0o755)
	}
	os.WriteFile(filepath.Join(home, ".local", "bin", "horde"), []byte(fakeHorde), 0o755)
	r := &rig{t: t, dir: dir, log: filepath.Join(dir, "calls.log"), now: time.Unix(1_000_000, 0)}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("FAKE_LOG", r.log)
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("FAKE_ROOT", filepath.Join(dir, "root"))
	t.Setenv("FAKE_STATE", "OPEN")
	t.Setenv("FAKE_STATE_SEQ", "")
	t.Setenv("FAKE_HEAD", prHead) // successive answers of the headRefOid view (FAIL: the call exits 1); the last repeats
	t.Setenv("FAKE_TEST_RC", "0")
	t.Setenv("FAKE_TESTED_TREE", "t1") // of the merge made here before the tests
	t.Setenv("FAKE_INSTALL_TREE", "t1")
	t.Setenv("FAKE_MERGE_OUT", "")
	t.Setenv("FAKE_MERGE_ERR", "")
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE") // successive answers of the mergeable view, space-separated; the last repeats
	t.Setenv("FAKE_VIEW_HEAD", prHead)      // the head each of those answers is about, likewise
	t.Setenv("FAKE_SHA", "abc1234def0000000000000000000000000000ab")
	t.Setenv("FAKE_REPO", "")
	t.Setenv("FAKE_SHA_LATE", "") // the number of first mergeCommit answers that are empty
	t.Setenv("GH_HINT", ghHint)   // every test runs with the hint block; TestGhHintBlockChangesNothing compares without it
	t.Setenv("FAKE_MAIN", "9f8e7d6000")
	t.Setenv("FAKE_SHORT", "9f8e7d6")
	t.Setenv("FAKE_VERSION", "9f8e7d6")
	t.Setenv("FAKE_PR_HEAD", "") // the merge commit's second parent; empty: it cannot be read
	t.Setenv("FAKE_PR_TREE", "")
	t.Setenv("FAKE_HELD_RC", "")
	t.Setenv("FAKE_MAIN_TREE", "")
	t.Setenv("FAKE_PR_RUN", "[]") // the answer of every `gh run list --event pull_request` (FAIL: the call exits 1)
	t.Setenv("HORDE_PR_HEAD", "")
	t.Setenv("SHIP_WAIT_SECONDS", "")
	r.checks(`[{"name":"test","state":"SUCCESS","bucket":"pass"}]`)
	r.runs(ciRun("completed", "success"))
	oldSleep, oldNow := sleep, now
	sleep = func(d time.Duration) { r.sleeps = append(r.sleeps, d); r.now = r.now.Add(d) }
	now = func() time.Time { return r.now }
	t.Cleanup(func() { sleep, now = oldSleep, oldNow })
	return r
}

// checks sets the answers of successive `gh pr checks` calls; the last one repeats.
func (r *rig) checks(answers ...string) { r.answers("checks", "n", answers) }

// runs sets the answers of successive `gh run list` calls (FAIL: the call exits 1); the last one repeats.
func (r *rig) runs(answers ...string) { r.answers("runs", "rn", answers) }

func (r *rig) answers(kind, counter string, answers []string) {
	os.Remove(filepath.Join(r.dir, counter))
	for i, a := range answers {
		os.WriteFile(filepath.Join(r.dir, fmt.Sprintf("%s.%d", kind, i+1)), []byte(a), 0o644)
		if i == len(answers)-1 {
			os.WriteFile(filepath.Join(r.dir, kind+".last"), []byte(a), 0o644)
		}
	}
}

const ciURL = "https://github.com/o/r/actions/runs/11"

// ciRun is the answer of `gh run list` for the commit the rig's origin/main names.
func ciRun(status, conclusion string) string {
	return fmt.Sprintf(`[{"conclusion":%q,"headSha":"9f8e7d6000","status":%q,"url":%q}]`, conclusion, status, ciURL)
}

func (r *rig) calls() []string {
	b, _ := os.ReadFile(r.log)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// wentOn says whether the ship went past the merge: the first step after it fetches with the tags.
func (r *rig) wentOn() bool {
	return r.count("git -C "+filepath.Join(r.dir, "root")+" fetch --tags") != 0
}

func (r *rig) count(prefix string) (n int) {
	for _, l := range r.calls() {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// do runs the program and checks the invariants of every run: the last line, the exit code, the scratch worktree
// removed, and nothing that touches the main checkout's tree or branch.
func (r *rig) do(wantCode int, wantLast string) string {
	r.t.Helper()
	return r.doArgs([]string{"7"}, wantCode, wantLast)
}

// doArgs is do with the program's arguments given.
func (r *rig) doArgs(args []string, wantCode int, wantLast string) string {
	r.t.Helper()
	var out strings.Builder
	code := ship(args, &out)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if code != wantCode || lines[len(lines)-1] != wantLast {
		r.t.Errorf("want %d %q, got %d:\n%s", wantCode, wantLast, code, out.String())
	}
	allowed := map[string]bool{"rev-parse": true, "fetch": true, "merge-base": true, "worktree": true, "diff": true, "ls-remote": true, "rev-list": true, "symbolic-ref": true, "status": true, "merge": true}
	var wts []string
	for _, l := range r.calls() {
		f := strings.Fields(l)
		if len(f) == 0 { // no call logged at all
			continue
		}
		if f[0] == "git" {
			dir := ""
			for f[1] == "-C" || f[1] == "-c" {
				if f[1] == "-C" {
					dir = f[2]
				}
				f = append(f[:1], f[3:]...)
			}
			ff := len(f) == 5 && f[2] == "--ff-only" && f[3] == "-q"
			if f[1] == "merge" && !ff && !(f[2] == "--no-ff" && slices.Contains(wts, dir)) {
				r.t.Errorf("merge other than --ff-only outside a scratch worktree: %s", l)
			}
			if !allowed[f[1]] {
				r.t.Errorf("git call that could touch the main checkout: %s", l)
			}
			if f[1] == "worktree" && f[2] == "add" {
				wts = append(wts, f[len(f)-2])
			}
		}
		if f[0] == "make" && (f[1] != "-C" || !slices.Contains(wts, f[2])) {
			r.t.Errorf("make outside a scratch worktree: %s", l)
		}
	}
	for _, wt := range wts {
		if r.count("git -C "+filepath.Join(r.dir, "root")+" worktree remove --force "+wt) != 1 {
			r.t.Errorf("scratch worktree %s not removed:\n%s", wt, strings.Join(r.calls(), "\n"))
		}
		if _, err := os.Stat(wt); err == nil {
			r.t.Errorf("scratch directory %s is left", wt)
		}
	}
	return out.String()
}

func TestHappyPathMergesInstallsAndSaysDone(t *testing.T) {
	r := newRig(t)
	t.Setenv("HORDE_PR_HEAD", prHead)
	out := r.do(0, "DONE")
	if r.count("gh pr merge 7 -R o/r --merge --delete-branch --match-head-commit "+prHead) != 1 {
		t.Errorf("merge call:\n%s", strings.Join(r.calls(), "\n"))
	}
	if !strings.Contains(out, "installing") || r.count("horde init /") != 1 || r.count("horde init --all") != 1 {
		t.Errorf("%s", out)
	}
}

func TestAlreadyMergedSkipsWaitingAndMerging(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_STATE", "MERGED")
	r.do(0, "DONE")
	if r.count("gh pr checks") != 0 || r.count("gh pr merge") != 0 {
		t.Errorf("%v", r.calls())
	}
}

func TestPendingThenPass(t *testing.T) {
	r := newRig(t)
	p := `[{"name":"a","state":"PENDING","bucket":"pending"}]`
	r.checks(p, p, `[{"name":"a","state":"SUCCESS","bucket":"pass"},{"name":"b","state":"SKIPPED","bucket":"skipping"}]`)
	out := r.do(0, "DONE")
	if r.count("gh pr checks") != 3 || len(r.sleeps) < 2 || r.sleeps[0] != 15*time.Second {
		t.Errorf("%d polls, sleeps %v", r.count("gh pr checks"), r.sleeps)
	}
	if !strings.Contains(out, "waiting for 1 check(s) to finish on pr:#7 (") || !strings.Contains(out, "merging pr:#7") {
		t.Errorf("the wait says nothing:\n%s", out)
	}
}

func TestFailedCheckStopsBeforeMerging(t *testing.T) {
	r := newRig(t)
	r.checks(`[{"name":"a","state":"FAILURE","bucket":"fail"},{"name":"b","state":"IN_PROGRESS","bucket":"pending"}]`)
	r.do(2, "CHECKS FAILED")
	if r.count("gh pr merge") != 0 {
		t.Error("merged")
	}
}

// gh pr checks exits 0 for a cancelled run: the bucket decides, not the exit code.
func TestCancelledCheckIsNotGreen(t *testing.T) {
	r := newRig(t)
	r.checks(`[{"name":"a","state":"SUCCESS","bucket":"pass"},{"name":"b","state":"CANCELLED","bucket":"cancel"}]`)
	r.do(2, "CHECKS CANCELLED")
	if r.count("gh pr merge") != 0 {
		t.Error("merged")
	}
}

func TestOnlySkippedOrUnknownBucketIsNotGreen(t *testing.T) {
	for _, a := range []string{`[{"name":"a","state":"?","bucket":"strange"}]`, `not json`} {
		r := newRig(t)
		r.checks(a)
		r.do(3, "GH UNREACHABLE")
		if r.count("gh pr merge") != 0 {
			t.Errorf("%q merged", a)
		}
	}
}

func TestExitCodeOfChecksDoesNotDecide(t *testing.T) {
	r := newRig(t)
	os.WriteFile(filepath.Join(r.dir, "checks.1.rc"), []byte("8"), 0o644)
	r.checks(`[{"name":"a","state":"QUEUED","bucket":"pending"}]`, `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
	r.do(0, "DONE")
}

func TestNoChecksForFiveMinutes(t *testing.T) {
	r := newRig(t)
	r.checks(`[]`)
	r.do(3, "NO CHECKS REPORTED")
	if got := r.now.Sub(time.Unix(1_000_000, 0)); got < 5*time.Minute || got > 6*time.Minute {
		t.Errorf("gave up after %v", got)
	}
}

func TestNoChecksReportedOnStderrCountsAsNone(t *testing.T) {
	r := newRig(t)
	os.WriteFile(filepath.Join(r.dir, "checks.1.err"), []byte("no checks reported on the 'x' branch"), 0o644)
	os.WriteFile(filepath.Join(r.dir, "checks.1.rc"), []byte("1"), 0o644)
	r.checks("", `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
	r.do(0, "DONE")
}

// A check that stays pending must not spin or hang: one overall deadline, polls 15 s apart, a line a minute.
func TestPendingForeverTimesOut(t *testing.T) {
	r := newRig(t)
	t.Setenv("SHIP_WAIT_SECONDS", "600")
	r.checks(`[{"name":"a","state":"QUEUED","bucket":"pending"}]`)
	out := r.do(3, "CHECKS TIMED OUT")
	if n := r.count("gh pr checks"); n < 35 || n > 45 {
		t.Errorf("%d polls in 600 s", n)
	}
	if n := strings.Count(out, "waiting for"); n < 9 || n > 11 {
		t.Errorf("%d progress lines in 10 minutes:\n%s", n, out)
	}
}

func TestDefaultDeadlineIsThirtyMinutes(t *testing.T) {
	r := newRig(t)
	r.checks(`[{"name":"a","state":"QUEUED","bucket":"pending"}]`)
	r.do(3, "CHECKS TIMED OUT")
	if got := r.now.Sub(time.Unix(1_000_000, 0)); got < 30*time.Minute || got > 31*time.Minute {
		t.Errorf("%v", got)
	}
}

func TestFiveNetworkFailuresInARow(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_NET_FAIL", "1")
	r.do(3, "GH UNREACHABLE")
	if r.count("gh pr view") != 5 || len(r.sleeps) != 4 || r.sleeps[0] != 20*time.Second {
		t.Errorf("%d calls, sleeps %v", r.count("gh pr view"), r.sleeps)
	}
}

func TestMergeFails(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGE_RC", "1")
	r.do(2, "MERGE FAILED")
	if r.wentOn() {
		t.Error("went on after a failed merge")
	}
}

func TestMergeFailsButPRIsMergedGoesOn(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGE_RC", "1")
	t.Setenv("FAKE_MERGE_OUT", "merge stdout")
	t.Setenv("FAKE_MERGE_ERR", "connection reset by peer")
	t.Setenv("FAKE_STATE_SEQ", "OPEN MERGED")
	out := r.do(0, "DONE")
	if !strings.Contains(out, "merge stdout") || !strings.Contains(out, "connection reset by peer") {
		t.Errorf("merge output dropped:\n%s", out)
	}
	if !strings.Contains(out, "the merge command failed, but pr:#7 is merged: going on") {
		t.Errorf("missing recheck line:\n%s", out)
	}
	if r.count("gh pr merge") != 1 || r.count("gh pr view 7 -R o/r --json state -q .state") != 2 {
		t.Errorf("unexpected gh calls:\n%s", strings.Join(r.calls(), "\n"))
	}
	if !strings.Contains(out, "installing") || r.count("make ") != 2 {
		t.Errorf("did not install:\n%s", out)
	}
}

func TestMergeFailsAndPRStillNotMerged(t *testing.T) {
	for _, st := range []string{"OPEN", "CLOSED"} {
		t.Run(st, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_MERGE_RC", "1")
			t.Setenv("FAKE_MERGE_ERR", "graph error")
			t.Setenv("FAKE_STATE_SEQ", "OPEN "+st)
			out := r.do(2, "MERGE FAILED")
			if !strings.Contains(out, "graph error") {
				t.Errorf("merge output dropped:\n%s", out)
			}
			if r.count("gh pr merge") != 1 || r.count("gh pr view 7 -R o/r --json state -q .state") != 2 || r.wentOn() {
				t.Errorf("unexpected calls:\n%s", strings.Join(r.calls(), "\n"))
			}
		})
	}
}

func TestMergeFailsAndStateCannotBeRead(t *testing.T) {
	for name, val := range map[string]string{"exit nonzero": "FAIL", "unusable": "EMPTY"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_MERGE_RC", "1")
			t.Setenv("FAKE_MERGE_ERR", "eof")
			t.Setenv("FAKE_STATE_SEQ", "OPEN "+val)
			out := r.do(2, "MERGE FAILED")
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if len(lines) < 2 {
				t.Fatalf("too few lines:\n%s", out)
			}
			before := lines[len(lines)-2]
			if !strings.Contains(before, "could not read the state") || !strings.Contains(before, "rerunning the same command is safe") {
				t.Errorf("line before MERGE FAILED:\n%q\nfull:\n%s", before, out)
			}
			if name == "unusable" && !strings.Contains(out, "gh pr view 7 -R o/r --json state -q .state gave no usable answer") {
				t.Errorf("unusable answer not named:\n%s", out)
			}
			if !strings.Contains(out, "eof") || r.count("gh pr merge") != 1 || r.count("gh pr view 7 -R o/r --json state -q .state") != 6 || r.wentOn() {
				t.Errorf("unexpected output or calls:\n%s\ncalls:\n%s", out, strings.Join(r.calls(), "\n"))
			}
		})
	}
}

func TestMergeFailsMergedChecksExpectedHead(t *testing.T) {
	want := "1111111111111111111111111111111111111111"
	other := "2222222222222222222222222222222222222222"
	t.Run("matches", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("HORDE_PR_HEAD", want)
		t.Setenv("FAKE_MERGE_RC", "1")
		t.Setenv("FAKE_STATE_SEQ", "OPEN MERGED")
		t.Setenv("FAKE_HEAD", want)
		out := r.do(0, "DONE")
		if !strings.Contains(out, "the merge command failed, but pr:#7 is merged: going on") || r.count("gh pr merge") != 1 || r.count("make ") != 2 {
			t.Errorf("%s\ncalls:\n%s", out, strings.Join(r.calls(), "\n"))
		}
	})
	t.Run("differs", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("HORDE_PR_HEAD", want)
		t.Setenv("FAKE_MERGE_RC", "1")
		t.Setenv("FAKE_STATE_SEQ", "OPEN MERGED")
		t.Setenv("FAKE_HEAD", want+" "+other)
		out := r.do(2, "MERGE FAILED")
		if strings.Contains(out, "going on") || !strings.Contains(out, want) || !strings.Contains(out, other) {
			t.Errorf("expected both heads and no going-on:\n%s", out)
		}
		if r.count("gh pr merge") != 1 || r.wentOn() {
			t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
		}
	})
	for name, second := range map[string]string{"unreadable": "FAIL", "unusable": "not-a-sha"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("HORDE_PR_HEAD", want)
			t.Setenv("FAKE_MERGE_RC", "1")
			t.Setenv("FAKE_STATE_SEQ", "OPEN MERGED")
			t.Setenv("FAKE_HEAD", want+" "+second)
			out := r.do(2, "MERGE FAILED")
			if strings.Contains(out, "going on") || !strings.Contains(out, "could not read the head of pr:#7 to check it against "+want) {
				t.Errorf("%s:\n%s", name, out)
			}
			if name == "unusable" && !strings.Contains(out, "gh pr view 7 -R o/r --json headRefOid -q .headRefOid gave no usable answer") {
				t.Errorf("unusable head answer not named:\n%s", out)
			}
			if r.count("gh pr merge") != 1 || r.count("gh pr view 7 -R o/r --json headRefOid -q .headRefOid") != 6 || r.wentOn() {
				t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
			}
		})
	}
	t.Run("rerun already merged differs", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("HORDE_PR_HEAD", want)
		t.Setenv("FAKE_STATE", "MERGED")
		t.Setenv("FAKE_HEAD", other)
		out := r.do(2, "MERGE FAILED")
		if !strings.Contains(out, want) || !strings.Contains(out, other) {
			t.Errorf("expected both heads:\n%s", out)
		}
		if r.count("gh pr merge") != 0 || r.wentOn() || r.count("make ") != 0 {
			t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
		}
	})
	t.Run("rerun already merged matches", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("HORDE_PR_HEAD", want)
		t.Setenv("FAKE_STATE", "MERGED")
		t.Setenv("FAKE_HEAD", want)
		r.do(0, "DONE")
		if r.count("gh pr merge") != 0 || r.count("gh pr view 7 -R o/r --json headRefOid -q .headRefOid") != 1 || r.count("make ") != 2 {
			t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
		}
	})
	t.Run("rerun already merged unreadable", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("HORDE_PR_HEAD", want)
		t.Setenv("FAKE_STATE", "MERGED")
		t.Setenv("FAKE_HEAD", "FAIL")
		out := r.do(3, "GH UNREACHABLE")
		if !strings.Contains(out, "could not read the head of pr:#7 to check it against "+want) {
			t.Errorf("%s", out)
		}
		if r.count("gh pr merge") != 0 || r.count("gh pr view 7 -R o/r --json headRefOid -q .headRefOid") != 5 || r.wentOn() {
			t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
		}
	})
}

func TestMergeCommitNotInOriginMain(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_INMAIN_RC", "1")
	r.do(2, "MERGE NOT IN MAIN")
	if r.count("make") != 1 { // the tests before the merge
		t.Error("installed")
	}
}

func TestMakeInstallFails(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MAKE_RC", "2")
	r.do(2, "INSTALL FAILED")
}

// The skill follows the binary: the installed horde installs it, once it is proven to be the merged commit. It comes last,
// so a skills directory that cannot be written stops nothing else.
func TestShipRefreshesTheSkill(t *testing.T) {
	r := newRig(t)
	out := r.do(0, "DONE")
	var horde []string
	for _, l := range r.calls() {
		if strings.HasPrefix(l, "horde ") {
			horde = append(horde, strings.Fields(l)[1])
		}
	}
	if want := []string{"version", "init", "init", "install"}; !slices.Equal(horde, want) {
		t.Errorf("horde calls %v, want %v", horde, want)
	}
	if !strings.Contains(out, "skill backup:      /b\nskill installed:   /s\nworkflow up to date: /w\n") || strings.Contains(out, "hooks") || strings.Contains(out, "binary stays") {
		t.Errorf("want the skill and workflow lines of horde install and no other:\n%s", out)
	}
}

func TestFailingSkillInstallIsNotDone(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_HORDE_INSTALL_RC", "1")
	out := r.do(2, "INSTALL FAILED (horde install)")
	if !strings.Contains(out, "horde: no backup") || !strings.Contains(out, "binary stays") || r.count("horde init") != 2 {
		t.Errorf("%s", out)
	}
}

func TestInstalledVersionDiffers(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_VERSION", "unknown")
	r.do(2, "INSTALLED BINARY IS NOT MAIN")
	if r.count("horde init") != 0 {
		t.Error("init ran")
	}
}

func TestFailingInitIsNotDone(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_INIT_RC", "1")
	r.do(2, "INIT FAILED")
}

func TestFailingInitAllIsNotDone(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_ALL_RC", "1")
	r.do(2, "INIT FAILED")
	if r.count("horde init --all") != 1 {
		t.Error("init --all did not run")
	}
}

func TestWorktreeAddFailureStillCleansUp(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_WT_FAIL", "1")
	r.do(2, "WORKTREE FAILED")
	// the directory is the one passed to worktree add, and it is gone
	for _, l := range r.calls() {
		if strings.Contains(l, "worktree add") {
			f := strings.Fields(l)
			if _, err := os.Stat(f[len(f)-2]); err == nil {
				t.Errorf("%s left behind", f[len(f)-2])
			}
		}
	}
}

func TestLocalMainBehindIsFastForwarded(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_BEHIND_RC", "1")
	out := r.do(0, "DONE")
	if !strings.Contains(out, "ship: main checkout fast-forwarded to 9f8e7d6") || strings.Contains(out, "NOTE") {
		t.Error(out)
	}
	// the guards run, in order, before the merge
	root := "git -C " + filepath.Join(r.dir, "root") + " "
	want := []string{"symbolic-ref --short HEAD", "status --porcelain --untracked-files=no", "merge-base --is-ancestor main 9f8e7d6000", "merge --ff-only -q 9f8e7d6000"}
	i := 0
	for _, l := range r.calls() {
		if i < len(want) && l == root+want[i] {
			i++
		}
	}
	if i != len(want) {
		t.Errorf("guards then merge, in order, not seen:\n%s", strings.Join(r.calls(), "\n"))
	}
}

func TestMainAlreadyAtShippedCommitPrintsNothing(t *testing.T) {
	r := newRig(t)
	out := r.do(0, "DONE")
	if strings.Contains(out, "NOTE") || strings.Contains(out, "fast-forwarded") || r.count("git -C "+filepath.Join(r.dir, "root")+" merge --ff-only") != 0 {
		t.Error(out)
	}
}

func TestOtherBranchOrDirtyOrDivergedIsANote(t *testing.T) {
	for name, env := range map[string][2]string{"branch": {"FAKE_BRANCH", "feature/x"}, "dirty": {"FAKE_DIRTY", " M a.go\n"}, "diverged": {"FAKE_FF_RC", "1"}} {
		t.Run(name, func(t *testing.T) { // a subtest each: t.Setenv of one case must not leak into the next
			r := newRig(t)
			t.Setenv("FAKE_BEHIND_RC", "1")
			t.Setenv(env[0], env[1])
			out := r.do(0, "DONE")
			if !strings.Contains(out, "NOTE: local main is behind origin/main") || strings.Contains(out, "fast-forwarded") || r.count("git -C "+filepath.Join(r.dir, "root")+" merge ") != 0 {
				t.Errorf("%s:\n%s", name, out)
			}
		})
	}
}

func TestTimedOutFastForwardSaysSoThenDone(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_BEHIND_RC", "1")
	t.Setenv("FAKE_FF_HANG", "1")
	old := mergeTimeout
	mergeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { mergeTimeout = old })
	out := r.do(0, "DONE")
	if !strings.Contains(out, "NOTE: local main is behind origin/main") || !strings.Contains(out, "fast-forward killed after 200ms") || !strings.Contains(out, "index.lock") {
		t.Error(out)
	}
}

func TestFailedFastForwardIsANoteWithTheErrorThenDone(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_BEHIND_RC", "1")
	t.Setenv("FAKE_FF_ERR", "error: untracked working tree file would be overwritten")
	out := r.do(0, "DONE")
	if !strings.Contains(out, "NOTE: local main is behind origin/main") || !strings.Contains(out, "untracked working tree file") || strings.Contains(out, "fast-forwarded") {
		t.Error(out)
	}
}

func TestUsage(t *testing.T) {
	for _, a := range [][]string{{}, {"x"}, {"1", "2"}, {""}} {
		newRig(t) // fakes on PATH: a regression must not reach the real git and gh
		if code := ship(a, &strings.Builder{}); code != 64 {
			t.Errorf("%v: %d", a, code)
		}
	}
}

func TestOnlySkippedChecksIsNoPassingCheck(t *testing.T) {
	r := newRig(t)
	r.checks(`[{"name":"a","state":"SKIPPED","bucket":"skipping"},{"name":"b","state":"SKIPPED","bucket":"skipping"}]`)
	r.do(3, "NO PASSING CHECK")
	if r.count("gh pr merge") != 0 {
		t.Error("merged")
	}
}

func TestEmptyMergeCommitStopsBeforeInstalling(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_SHA", "")
	r.do(2, "MERGE NOT IN MAIN")
	if r.count("make") != 1 { // the tests before the merge
		t.Error("installed")
	}
}

// SIGTERM, SIGINT or SIGHUP (a closed terminal) while make runs: the scratch worktree and directory go, the last line says why, exit 3.
func TestSignalRemovesScratchWorktree(t *testing.T) {
	// under nohup this process ignores SIGHUP and its children would too; a caught signal is back to its default after exec
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		r := newRig(t)
		t.Setenv("FAKE_MAKE_HANG", "1")
		t.Setenv("FAKE_STATE", "MERGED")
		bin := filepath.Join(r.dir, "shipbin")
		if o, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, o)
		}
		cmd := exec.Command(bin, "7")
		var out strings.Builder
		cmd.Stdout = &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; r.count("make") == 0; i++ {
			if i > 200 {
				cmd.Process.Kill()
				t.Fatal("make never started")
			}
			time.Sleep(50 * time.Millisecond)
		}
		child := 0
		for i := 0; child == 0 && i < 200; i++ {
			b, _ := os.ReadFile(filepath.Join(r.dir, "child"))
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			time.Sleep(10 * time.Millisecond)
		}
		cmd.Process.Signal(sig)
		err := cmd.Wait()
		if child == 0 || syscall.Kill(child, 0) == nil && !gone(child) {
			t.Errorf("%v: what make started (%d) is still running", sig, child)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 || lines[len(lines)-1] != "INTERRUPTED" {
			t.Errorf("%v: %v\n%s", sig, err, out.String())
		}
		for _, l := range r.calls() {
			if strings.Contains(l, "worktree add") {
				f := strings.Fields(l)
				wt := f[len(f)-2]
				if r.count("git -C "+filepath.Join(r.dir, "root")+" worktree remove --force "+wt) != 1 {
					t.Errorf("%v: worktree not removed", sig)
				}
				if _, err := os.Stat(wt); err == nil {
					t.Errorf("%v: %s left behind", sig, wt)
				}
			}
		}
	}
}

// Under nohup a closed terminal must not end the ship: SIGHUP stays ignored, SIGTERM still ends it.
func TestIgnoredHangupStaysIgnored(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MAKE_HANG", "1")
	t.Setenv("FAKE_STATE", "MERGED")
	bin := filepath.Join(r.dir, "shipbin")
	if o, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	cmd := exec.Command("sh", "-c", `trap "" HUP; exec "$0" 7`, bin)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; r.count("make") == 0; i++ {
		if i > 200 {
			cmd.Process.Kill()
			t.Fatal("make never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	cmd.Process.Signal(syscall.SIGHUP)
	select {
	case err := <-done:
		t.Fatalf("an ignored SIGHUP ended the ship: %v", err)
	case <-time.After(time.Second):
	}
	cmd.Process.Signal(syscall.SIGTERM)
	<-done
}

// gone waits up to 5 s for a killed process to leave the process table.
func gone(pid int) bool {
	for i := 0; i < 100; i++ {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// A ship tags nothing: no tag lookup, no release; the installed describe name of an untagged commit is accepted.
func TestShipCreatesNoRelease(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.2.8")
	t.Setenv("FAKE_VERSION", "v0.2.8-3-g9f8e7d6 (9f8e7d6)")
	r.do(0, "DONE")
	root := "git -C " + filepath.Join(r.dir, "root") + " "
	if r.count("gh release") != 0 || r.count(root+"tag") != 0 {
		t.Errorf("a ship tagged or released:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// A bare tag as the describe part must name the shipped commit through refs/tags; the -g form is matched without git,
// so an abbreviation that became ambiguous after the build still passes.
func TestInstalledVersionNamesHead(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_VERSION", "v0.2.8 (9f8e7d6)")
	t.Setenv("FAKE_LOCAL_TAGS", "v0.2.7=1111111000 v0.2.8=9f8e7d6000")
	r.do(0, "DONE")
	if r.count("git -C "+filepath.Join(r.dir, "root")+" rev-parse --verify -q refs/tags/v0.2.8^{commit}") != 1 {
		t.Errorf("the tag was not resolved:\n%s", strings.Join(r.calls(), "\n"))
	}
	r = newRig(t)
	t.Setenv("FAKE_VERSION", "v0.2.8-3-g9f8e7d6 (9f8e7d6)")
	r.do(0, "DONE")
	if n := r.count("git -C " + filepath.Join(r.dir, "root") + " rev-parse --verify -q"); n != 0 {
		t.Errorf("the -g form asked git %d times", n)
	}
}

// The version must name the shipped commit both in its parentheses and in its describe part.
func TestInstalledVersionOfAnotherCommitFails(t *testing.T) {
	for name, c := range map[string][2]string{
		"tag of another commit": {"v0.2.7 (9f8e7d6)", "v0.2.7=1111111000"},
		"unknown tag":           {"v0.2.9 (9f8e7d6)", "v0.2.7=1111111000"},
		"-g of another commit":  {"v0.2.8-3-g1234567 (9f8e7d6)", ""},
		"another short":         {"v0.2.8-3-g9f8e7d6 (1234567)", ""},
		"option-like describe":  {"--all (9f8e7d6)", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_VERSION", c[0])
			t.Setenv("FAKE_LOCAL_TAGS", c[1])
			r.do(2, "INSTALLED BINARY IS NOT MAIN")
			if r.count("horde init") != 0 {
				t.Error("init ran")
			}
		})
	}
}

func TestReleaseTagsNextPatchAtOriginMain(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.0\nv0.1.9\nv0.1.10")
	out := r.doArgs([]string{"--release"}, 0, "DONE")
	want := "gh release create v0.1.11 -R o/r --target 9f8e7d6000 --title v0.1.11 --generate-notes"
	if r.count(want) != 1 || r.count("gh release create") != 1 {
		t.Errorf("want %q once, calls:\n%s", want, strings.Join(r.calls(), "\n"))
	}
	if !strings.Contains(out, "released v0.1.11 at 9f8e7d6") || r.count("make") != 0 || r.count("horde ") != 0 {
		t.Errorf("%s\ncalls:\n%s", out, strings.Join(r.calls(), "\n"))
	}
	root := "git -C " + filepath.Join(r.dir, "root") + " "
	if r.count(root+"fetch --tags origin") != 2 || r.count(root+"rev-list --count c-v0.1.10..9f8e7d6000") != 1 {
		t.Errorf("fetches or new-commit count:\n%s", strings.Join(r.calls(), "\n"))
	}
}

func TestFirstReleaseIsV010(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "")
	r.doArgs([]string{"--release"}, 0, "DONE")
	if r.count("gh release create v0.1.0 -R o/r --target 9f8e7d6000 --title v0.1.0 --generate-notes") != 1 {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
}

func TestReleaseWithVersionAndNotesFile(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.2.8")
	notes := filepath.Join(r.dir, "notes.md")
	os.WriteFile(notes, []byte("group notes\n"), 0o644)
	for _, args := range [][]string{{"--release", "--notes-file", notes, "v0.3.0"}, {"--release", "v0.3.0", "--notes-file", notes}} {
		os.Remove(r.log)
		os.Remove(filepath.Join(r.dir, "released")) // the fake tag of the previous form
		out := r.doArgs(args, 0, "DONE")
		want := "gh release create v0.3.0 -R o/r --target 9f8e7d6000 --title v0.3.0 --notes-file " + notes
		if r.count(want) != 1 || r.count("gh release create") != 1 || !strings.Contains(out, "released v0.3.0 at 9f8e7d6") {
			t.Errorf("%v: want %q once:\n%s\ncalls:\n%s", args, want, out, strings.Join(r.calls(), "\n"))
		}
	}
}

func TestReleaseVersionMustBeAboveTheHighestTag(t *testing.T) {
	for _, v := range []string{"v0.1.5", "v0.1.10"} {
		r := newRig(t)
		t.Setenv("FAKE_TAGS", "v0.1.0\nv0.1.10")
		r.doArgs([]string{"--release", v}, 2, "VERSION NOT ABOVE v0.1.10")
		if r.count("gh release") != 0 {
			t.Errorf("%s released", v)
		}
	}
}

func TestReleaseAlreadyTaggedHead(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.3")
	t.Setenv("FAKE_POINTS_AT", "v0.1.4")
	r.doArgs([]string{"--release"}, 0, "already released v0.1.4 at 9f8e7d6")
	if r.count("gh release") != 0 {
		t.Errorf("released twice:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// An annotated tag on origin counts by its peeled commit.
func TestReleaseAnnotatedTagAtHead(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_ANNOTATED", "v0.1.4")
	r.doArgs([]string{"--release"}, 0, "already released v0.1.4 at 9f8e7d6")
	if r.count("gh release") != 0 {
		t.Error("released twice")
	}
}

// Local tags never count: a stale local v* tag missing on origin moves neither the next tag nor the base, and a local
// tag of the chosen name stops the release before gh is called.
func TestReleaseReadsOriginTagsNotLocalOnes(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.4")
	t.Setenv("FAKE_LOCAL_TAGS", "v0.9.0=3333333000")
	r.doArgs([]string{"--release"}, 0, "DONE")
	if r.count("gh release create v0.1.5 ") != 1 {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
	r = newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.4")
	t.Setenv("FAKE_LOCAL_TAGS", "v0.1.5=3333333000")
	out := r.doArgs([]string{"--release"}, 2, "LOCAL TAG EXISTS")
	if r.count("gh release") != 0 || !strings.Contains(out, "v0.1.5 exists in the local repository") {
		t.Errorf("%s\ncalls:\n%s", out, strings.Join(r.calls(), "\n"))
	}
}

func TestReleaseWithNoNewCommits(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.4")
	t.Setenv("FAKE_NEW", "0")
	r.doArgs([]string{"--release"}, 0, "NOTHING TO RELEASE")
	if r.count("gh release") != 0 {
		t.Errorf("released:\n%s", strings.Join(r.calls(), "\n"))
	}
}

func TestReleaseCreateFailure(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.4")
	t.Setenv("FAKE_RELEASE_RC", "1")
	r.doArgs([]string{"--release"}, 2, "RELEASE FAILED")
}

// A failed lookup never reads as "no tag" or "new commits": it would release the same commit twice.
func TestReleaseFailedLookupCreatesNoRelease(t *testing.T) {
	for name, env := range map[string][2]string{"ls-remote": {"FAKE_LSREMOTE_FAIL", "1"}, "rev-list": {"FAKE_REVLIST_FAIL", "1"}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_TAGS", "v0.1.4")
			t.Setenv(env[0], env[1])
			out := r.doArgs([]string{"--release"}, 2, "CANNOT LIST TAGS")
			if !strings.Contains(out, "fatal:") || r.count("gh release") != 0 {
				t.Errorf("%s", out)
			}
		})
	}
}

func TestReleaseUnresolvableOriginMainOrFailedFetch(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_RESOLVE_ERR", "fatal: Needed a single revision")
	out := r.doArgs([]string{"--release"}, 2, "CANNOT RESOLVE ORIGIN/MAIN")
	if !strings.Contains(out, "fatal: Needed a single revision") || r.count("gh release") != 0 {
		t.Errorf("%s", out)
	}
	r = newRig(t)
	t.Setenv("FAKE_FETCH_RC", "1")
	t.Setenv("FAKE_FETCH_ERR", "! [rejected] v0.1.4 -> v0.1.4 (would clobber existing tag)")
	out = r.doArgs([]string{"--release"}, 3, "FETCH FAILED")
	if r.count("gh release") != 0 || !strings.Contains(out, "would clobber existing tag") {
		t.Errorf("released after a failed fetch, or git's reason dropped:\n%s", out)
	}
}

// The release exists once gh made it: a failed fetch of its tag afterwards is a note, not a failure.
func TestReleaseFetchFailureAfterCreateIsANote(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_TAGS", "v0.1.4")
	t.Setenv("FAKE_FETCH_FAIL_FROM", "2")
	out := r.doArgs([]string{"--release"}, 0, "DONE")
	if r.count("gh release create v0.1.5 ") != 1 || !strings.Contains(out, "released v0.1.5 at 9f8e7d6") ||
		!strings.Contains(out, "NOTE: v0.1.5 is released on GitHub, but fetching its tag failed") || !strings.Contains(out, "fatal: unable to access origin") {
		t.Errorf("%s", out)
	}
}

// Usage errors call nothing; the rig keeps a regression from reaching the real git and gh.
func TestReleaseUsage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.md")
	for _, a := range [][]string{{"--release", "x"}, {"--release", "0.3.0"}, {"--release", "--notes-file"}, {"--release", "--notes-file", ""}, {"--release", "--notes-file", "", "v1.0.0"},
		{"--release", "v1.0.0", "v1.0.1"}, {"--release", "--notes-file", missing}, {"7", "--release"}} {
		r := newRig(t)
		if code := ship(a, &strings.Builder{}); code != 64 || r.count("gh ") != 0 || r.count("git ") != 0 {
			t.Errorf("%v: %d, calls:\n%s", a, code, strings.Join(r.calls(), "\n"))
		}
	}
}

// origin/main has moved past the PR's merge commit: build and version check both use the one resolved commit.
func TestOriginMainAheadOfTheMergeCommit(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_STATE", "MERGED")
	t.Setenv("FAKE_VERSION", "v0.1.0-2-g9f8e7d6 (9f8e7d6)")
	root := filepath.Join(r.dir, "root")
	r.do(0, "DONE")
	r.do(0, "DONE")
	if r.count("gh release") != 0 {
		t.Errorf("a ship released:\n%s", strings.Join(r.calls(), "\n"))
	}
	added := 0
	for _, l := range r.calls() {
		if strings.HasPrefix(l, "git -C "+root+" worktree add ") && strings.HasSuffix(l, " 9f8e7d6000") {
			added++
		}
	}
	if added != 2 || r.count("git -C "+root+" rev-parse --short 9f8e7d6000") != 2 {
		t.Errorf("build and version check at the resolved commit:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// A PR that conflicts with its base stops at once: no tests (pr:#362: 13 minutes of them, 2026-12-24), no checks wait, no merge, exit 3 like the other "nothing merged" ends.
func TestConflictingPRStopsBeforeTheWait(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "CONFLICTING")
	r.checks(`[]`)
	out := r.do(3, "PR CONFLICTS WITH BASE")
	if r.count("gh pr merge") != 0 || r.count("gh pr checks") != 0 || r.count("make") != 0 || len(r.sleeps) != 1 { // the one re-read
		t.Errorf("sleeps %v, calls:\n%s", r.sleeps, strings.Join(r.calls(), "\n"))
	}
	if !strings.Contains(out, "DIRTY") || !strings.Contains(out, "ship: pr:#7 is CONFLICTING") {
		t.Errorf("merge state not shown:\n%s", out)
	}
}

// GitHub still computing at first is waited for before the tests, and its CONFLICTING then starts none.
func TestConflictAfterUnknownStopsBeforeTheTests(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "UNKNOWN FAIL UNKNOWN CONFLICTING")
	r.do(3, "PR CONFLICTS WITH BASE")
	if r.count("make") != 0 || r.count("gh pr checks") != 0 || len(r.sleeps) != 4 {
		t.Errorf("sleeps %v, calls:\n%s", r.sleeps, strings.Join(r.calls(), "\n"))
	}
}

// Right after a push GitHub may still answer for the head before it: one CONFLICTING before the tests is read again.
func TestOneStaleConflictBeforeTheTestsIsReadAgain(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "CONFLICTING UNKNOWN MERGEABLE")
	r.do(0, "DONE")
	if r.count("gh pr merge") != 1 || len(r.sleeps) != 2 {
		t.Errorf("sleeps %v, calls:\n%s", r.sleeps, strings.Join(r.calls(), "\n"))
	}
}

// A CONFLICTING about another head than the one being shipped is no answer yet: waited for as UNKNOWN.
func TestConflictOfAnotherHeadBeforeTheTestsIsNoAnswer(t *testing.T) {
	r := newRig(t)
	other := strings.Repeat("2", 40)
	t.Setenv("FAKE_MERGEABLE", "CONFLICTING CONFLICTING CONFLICTING MERGEABLE")
	t.Setenv("FAKE_VIEW_HEAD", other+" "+other+" "+other+" "+prHead)
	r.do(0, "DONE")
	if r.count("gh pr merge") != 1 || len(r.sleeps) != 3 {
		t.Errorf("sleeps %v, calls:\n%s", r.sleeps, strings.Join(r.calls(), "\n"))
	}
}

// The base moved while the checks ran: the conflict ends the wait at the poll that sees it twice.
func TestConflictDuringTheWaitStopsIt(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE MERGEABLE MERGEABLE CONFLICTING") // the first is read before the tests
	r.checks(`[{"name":"a","state":"PENDING","bucket":"pending"}]`)
	r.do(3, "PR CONFLICTS WITH BASE")
	if r.count("gh pr merge") != 0 || r.count("gh pr checks") != 2 || len(r.sleeps) != 3 {
		t.Errorf("sleeps %v, calls:\n%s", r.sleeps, strings.Join(r.calls(), "\n"))
	}
}

// During the checks wait, a CONFLICTING about another head than the one being shipped is no answer yet.
func TestWaitForChecksIgnoresStaleConflictingHead(t *testing.T) {
	r := newRig(t)
	other := strings.Repeat("2", 40)
	t.Setenv("FAKE_MERGEABLE", "UNKNOWN UNKNOWN UNKNOWN UNKNOWN UNKNOWN CONFLICTING CONFLICTING CONFLICTING MERGEABLE")
	t.Setenv("FAKE_VIEW_HEAD", prHead+" "+prHead+" "+prHead+" "+prHead+" "+prHead+" "+other+" "+other+" "+other+" "+prHead)
	p := `[{"name":"a","state":"PENDING","bucket":"pending"}]`
	r.checks(p, p, p, `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
	r.do(0, "DONE")
	if r.count("gh pr merge") != 1 {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// During the checks wait, one CONFLICTING for the shipped head is read again before aborting.
func TestWaitForChecksRequiresTwoConflictsForHead(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE CONFLICTING MERGEABLE")
	r.do(0, "DONE")
	if r.count("gh pr merge") != 1 || len(r.sleeps) != 1 {
		t.Errorf("sleeps %v, calls:\n%s", r.sleeps, strings.Join(r.calls(), "\n"))
	}
}

// A PR whose head really changed while waiting (CONFLICTING for the new head) is refused without merging on unconfirmed checks.
func TestHeadChangeDuringChecksWaitRefused(t *testing.T) {
	r := newRig(t)
	other := strings.Repeat("2", 40)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE CONFLICTING")
	t.Setenv("FAKE_VIEW_HEAD", prHead+" "+other)
	r.do(3, "GH UNREACHABLE")
	if r.count("gh pr merge") != 0 || r.count("gh pr view 7 -R o/r --json mergeable") != 1+maxFailures {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// Stale CONFLICTING for another head with green checks in the same poll waits for a confirming poll instead of merging on possibly stale checks.
func TestWaitForChecksStaleConflictDoesNotAcceptGreen(t *testing.T) {
	r := newRig(t)
	other := strings.Repeat("2", 40)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE CONFLICTING MERGEABLE")
	t.Setenv("FAKE_VIEW_HEAD", prHead+" "+other+" "+prHead)
	r.checks(`[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
	r.do(0, "DONE")
	if r.count("gh pr view 7 -R o/r --json mergeable") != 3 || r.count("gh pr merge") != 1 {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// A MERGEABLE answer between two CONFLICTING reads resets the conflict counter during the checks wait.
func TestWaitForChecksResetsConflictCountOnMergeable(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE CONFLICTING MERGEABLE CONFLICTING MERGEABLE")
	p := `[{"name":"a","state":"PENDING","bucket":"pending"}]`
	r.checks(p, `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
	r.do(0, "DONE")
	if r.count("gh pr merge") != 1 {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// Both shipRun and release pass the explicit origin/main refspec when fetching tags so single-branch clones do not keep a stale origin/main.
func TestFetchTagsIncludesMainRefspec(t *testing.T) {
	const spec = "fetch --tags origin +refs/heads/main:refs/remotes/origin/main"
	t.Run("ship", func(t *testing.T) {
		r := newRig(t)
		r.do(0, "DONE")
		root := "git -C " + filepath.Join(r.dir, "root") + " "
		if r.count(root+spec) != 1 {
			t.Errorf("want %q once, calls:\n%s", root+spec, strings.Join(r.calls(), "\n"))
		}
	})
	t.Run("release", func(t *testing.T) {
		r := newRig(t)
		t.Setenv("FAKE_TAGS", "v0.1.10")
		r.doArgs([]string{"--release"}, 0, "DONE")
		root := "git -C " + filepath.Join(r.dir, "root") + " "
		if r.count(root+spec) != 1 {
			t.Errorf("want %q once, calls:\n%s", root+spec, strings.Join(r.calls(), "\n"))
		}
	})
}

// UNKNOWN is GitHub still computing: not a conflict, re-read each poll, at most maxFailures times before the tests; still
// UNKNOWN at green merges as before.
func TestUnknownMergeableIsNotAConflict(t *testing.T) {
	p := `[{"name":"a","state":"PENDING","bucket":"pending"}]`
	for name, c := range map[string]struct {
		m     string
		views int // before the tests, then one for each of the three polls of the checks
	}{"then mergeable": {"UNKNOWN UNKNOWN MERGEABLE", 3 + 3}, "unknown to the end": {"UNKNOWN", maxFailures + 3}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			t.Setenv("FAKE_MERGEABLE", c.m)
			r.checks(p, p, `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
			r.do(0, "DONE")
			if r.count("gh pr view 7 -R o/r --json mergeable,mergeStateStatus") != c.views || r.count("gh pr merge") != 1 {
				t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
			}
		})
	}
}

// An unreadable mergeable view is never a pass: five in a row is GH UNREACHABLE, a readable answer resets the count.
func TestUnreadableMergeableView(t *testing.T) {
	for name, m := range map[string]string{"failing": "FAIL", "not json": "GARBAGE", "empty": "''", "failing after the tests": "MERGEABLE FAIL"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if m == "''" {
				t.Setenv("FAKE_VIEW_RC", "0") // exit 0, no output
			} else {
				t.Setenv("FAKE_MERGEABLE", m)
			}
			r.do(3, "GH UNREACHABLE")
			views, tests := 5, 0
			if strings.HasPrefix(m, "MERGEABLE") {
				views, tests = 6, 1
			}
			if r.count("gh pr view 7 -R o/r --json mergeable") != views || r.count("make") != tests || r.count("gh pr merge") != 0 {
				t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
			}
		})
	}
	// a readable answer between two runs of four failures resets the count: ten polls, then green
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE FAIL FAIL FAIL FAIL MERGEABLE FAIL FAIL FAIL FAIL MERGEABLE")
	p := `[{"name":"a","state":"PENDING","bucket":"pending"}]`
	r.checks(p, p, p, p, p, p, p, p, p, `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
	r.do(0, "DONE")
	if r.count("gh pr view 7 -R o/r --json mergeable") != 11 || r.count("gh pr merge") != 1 {
		t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
	}
}

// A view outage must not hide a real failure of the checks behind GH UNREACHABLE.
func TestUnreadableViewStillShowsFailedChecks(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_MERGEABLE", "MERGEABLE FAIL")
	r.checks(`[{"name":"a","state":"FAILURE","bucket":"fail"}]`)
	r.do(2, "CHECKS FAILED")
	if r.count("gh pr merge") != 0 {
		t.Error("merged")
	}
}

// The hint block beside gh's answers changes nothing: each path gives the same exit, output and gh calls without it.
func TestGhHintBlockChangesNothing(t *testing.T) {
	fail := `[{"name":"a","state":"FAILURE","bucket":"fail"}]`
	for _, c := range []struct {
		name string
		set  func(t *testing.T, r *rig)
		code int
		last string
	}{
		{"open, checks pass", func(*testing.T, *rig) {}, 0, "DONE"},
		{"already merged", func(t *testing.T, _ *rig) { t.Setenv("FAKE_STATE", "MERGED") }, 0, "DONE"},
		{"conflict", func(t *testing.T, _ *rig) { t.Setenv("FAKE_MERGEABLE", "CONFLICTING") }, 3, "PR CONFLICTS WITH BASE"},
		{"failed checks", func(_ *testing.T, r *rig) { r.checks(fail) }, 2, "CHECKS FAILED"},
		{"no checks on stderr, then pass", func(_ *testing.T, r *rig) {
			os.WriteFile(filepath.Join(r.dir, "checks.1.err"), []byte("no checks reported on the 'x' branch"), 0o644)
			os.WriteFile(filepath.Join(r.dir, "checks.1.rc"), []byte("1"), 0o644)
			r.checks("", `[{"name":"a","state":"SUCCESS","bucket":"pass"}]`)
		}, 0, "DONE"},
	} {
		var outs [2]string
		var gh [2]int
		for i, variant := range []string{"plain", "hint"} {
			t.Run(c.name+"/"+variant, func(t *testing.T) {
				r := newRig(t)
				if variant == "plain" {
					t.Setenv("GH_HINT", "")
				}
				c.set(t, r)
				outs[i], gh[i] = r.do(c.code, c.last), r.count("gh ")
			})
		}
		if outs[0] != outs[1] || gh[0] != gh[1] {
			t.Errorf("%s: plain and hint differ: %d vs %d gh calls\n%s\n---\n%s", c.name, gh[0], gh[1], outs[0], outs[1])
		}
	}
}

// An answer without the expected line is an error that names the gh command and its output, never a zero value.
func TestUnreadableGhAnswerIsNamed(t *testing.T) {
	for _, c := range []struct{ name, env, val, cmd, last string }{
		{"repo", "FAKE_REPO", "not a slug", "gh repo view --json nameWithOwner -q .nameWithOwner", "GH UNREACHABLE"},
		{"state", "FAKE_STATE", "", "gh pr view 7 -R o/r --json state -q .state", "GH UNREACHABLE"},
		{"merge commit", "FAKE_SHA", "abc1234def", "gh pr view 7 -R o/r --json mergeCommit -q .mergeCommit.oid", "MERGE NOT IN MAIN"},
		{"checks", "", "", "gh pr checks 7 -R o/r --json name,state,bucket", "GH UNREACHABLE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			if c.env != "" {
				t.Setenv(c.env, c.val)
			} else {
				r.checks("not json")
			}
			code := 3
			if c.last == "MERGE NOT IN MAIN" {
				code = 2
				t.Setenv("FAKE_STATE", "MERGED")
			}
			out := r.do(code, c.last)
			if !strings.Contains(out, c.cmd) || !strings.Contains(out, "hint: if you need to wait") {
				t.Errorf("the command or its output is not named:\n%s", out)
			}
			if r.count("gh pr merge") != 0 || r.wentOn() && c.name != "merge commit" || r.count("horde ") != 0 {
				t.Errorf("went on:\n%s", strings.Join(r.calls(), "\n"))
			}
			if c.name == "state" || c.name == "merge commit" { // an unusable answer is asked again, like a failed call
				if n := r.count(c.cmd); n != 5 {
					t.Errorf("%d tries, want 5", n)
				}
			}
		})
	}
}

// A merge commit GitHub does not show yet is asked again; the ship goes on once it shows.
func TestLateMergeCommitIsRetried(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_STATE", "MERGED")
	t.Setenv("FAKE_SHA_LATE", "2")
	r.do(0, "DONE")
	if n := r.count("gh pr view 7 -R o/r --json mergeCommit"); n != 3 {
		t.Errorf("%d tries, want 3", n)
	}
}

// ghJSON takes the first whole JSON value that starts a line, whatever surrounds it.
func TestGhJSONTakesTheDocument(t *testing.T) {
	for name, in := range map[string]string{
		"plain":            `{"a":1}`,
		"hint around":      ghHint + "\n" + `{"a":1}` + "\n" + ghHint + "\n",
		"notice line":      "[notice] gh is updating\n" + `{"a":1}` + "\n",
		"several lines":    "{\n  \"a\": 1\n}\n",
		"trailing garbage": `{"a":1}` + "\n[not json\n",
	} {
		var v struct{ A int }
		if !ghJSON(in, &v) || v.A != 1 {
			t.Errorf("%s: %v %+v", name, ghJSON(in, &v), v)
		}
	}
	for name, in := range map[string]string{"empty": "", "hint only": ghHint, "cut": `{"a":`, "notice only": "[notice] x\n"} {
		var v struct{ A int }
		if ghJSON(in, &v) {
			t.Errorf("%s: read %+v", name, v)
		}
	}
}

// made fails unless make ran exactly these targets, in this order.
func (r *rig) made(targets ...string) {
	r.t.Helper()
	var got []string
	for _, l := range r.calls() {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "make" {
			got = append(got, strings.Join(f[3:], " "))
		}
	}
	if !slices.Equal(got, targets) {
		r.t.Errorf("make targets %q, want %q", got, targets)
	}
}

const runList = "gh run list -R o/r --workflow ci.yml --branch main --event push --commit 9f8e7d6000 "

// CI passed on the commit: it is installed. The run asked for is that of the commit installed
// (origin/main, resolved once), not of the PR's merge commit, which another merge may have overtaken.
func TestMainRunPassedInstalls(t *testing.T) {
	r := newRig(t)
	r.runs("[]", ciRun("queued", ""), ciRun("in_progress", ""), ciRun("completed", "success"))
	out := r.do(0, "DONE")
	r.made("test-full", "install-only")
	if r.count(runList) != 4 || !strings.Contains(out, "CI passed on 9f8e7d6000: "+ciURL) {
		t.Errorf("%s\ncalls:\n%s", out, strings.Join(r.calls(), "\n"))
	}
	if len(r.sleeps) != 3 || r.sleeps[0] != 15*time.Second || !strings.Contains(out, "ship: waiting for the CI run of 9f8e7d6000 to start (") {
		t.Errorf("sleeps %v:\n%s", r.sleeps, out)
	}
}

func TestMainRunFailedInstallsNothing(t *testing.T) {
	for _, c := range []string{"failure", "timed_out"} {
		t.Run(c, func(t *testing.T) {
			r := newRig(t)
			r.runs(ciRun("in_progress", ""), ciRun("completed", c))
			out := r.do(2, "MAIN CHECKS FAILED")
			r.made("test-full")
			if !strings.Contains(out, c) || !strings.Contains(out, ciURL) || r.count("horde ") != 0 || r.count("gh pr merge") != 1 {
				t.Errorf("%s\ncalls:\n%s", out, strings.Join(r.calls(), "\n"))
			}
		})
	}
}

// Without a readable result the ship goes on: this machine tested the files. One line says why, and no path ends with exit 3.
func TestMainRunWithoutResultGoesOn(t *testing.T) {
	other := strings.ReplaceAll(ciRun("completed", "success"), "9f8e7d6000", "1111111000")
	for name, c := range map[string]struct {
		answers []string
		why     string
		calls   int // 0: bounded by the clock below
		min     time.Duration
	}{
		"no run":             {[]string{"[]"}, "no CI run of 9f8e7d6000 after 5m0s", 0, 5 * time.Minute},
		"call fails":         {[]string{"FAIL"}, `gave no usable answer: "HTTP 404: workflow ci.yml not found"; going on`, 5, 80 * time.Second},
		"unusable":           {[]string{"not json"}, "gave no usable answer", 5, 80 * time.Second},
		"another commit":     {[]string{other}, "gave no usable answer", 5, 80 * time.Second},
		"unknown status":     {[]string{ciRun("strange", "")}, "gave no usable answer", 5, 80 * time.Second},
		"no conclusion":      {[]string{ciRun("completed", "")}, "gave no usable answer", 5, 80 * time.Second},
		"cancelled":          {[]string{ciRun("completed", "cancelled")}, "ended cancelled (" + ciURL + ")", 1, 0},
		"skipped":            {[]string{ciRun("completed", "skipped")}, "ended skipped (" + ciURL + ")", 1, 0},
		"pending":            {[]string{ciRun("in_progress", "")}, "still not finished after 15m0s", 0, 15 * time.Minute},
		"failures, then run": {[]string{"FAIL", "FAIL", "FAIL", "FAIL", ciRun("queued", ""), "FAIL", "FAIL", "FAIL", "FAIL", ciRun("completed", "cancelled")}, "ended cancelled", 10, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.runs(c.answers...)
			out := r.do(0, "DONE")
			r.made("test-full", "install-only")
			if n := strings.Count(out, "; going on without it"); n != 1 || !strings.Contains(out, c.why) {
				t.Errorf("%d fallback lines, want one with %q:\n%s", n, c.why, out)
			}
			if n := r.count(runList); c.calls != 0 && n != c.calls {
				t.Errorf("%d calls, want %d", n, c.calls)
			}
			if got := r.now.Sub(time.Unix(1_000_000, 0)); got < c.min || (c.min > 0 && got > c.min+time.Minute) {
				t.Errorf("waited %v, want about %v", got, c.min)
			}
		})
	}
}

const (
	mergeSha  = "9f8e7d6000000000000000000000000000000000"
	prHead    = "3333333333333333333333333333333333333333"
	prURL     = "https://github.com/o/r/actions/runs/22"
	prRunList = "gh run list -R o/r --workflow ci.yml --event pull_request --commit " + prHead + " "
)

func prRun(head, status, conclusion string) string {
	return fmt.Sprintf(`[{"conclusion":%q,"headSha":%q,"status":%q,"url":%q}]`, conclusion, head, status, prURL)
}

// mergeRun is ciRun for the commit proved installs.
func mergeRun(status, conclusion string) string {
	return strings.ReplaceAll(ciRun(status, conclusion), "9f8e7d6000", mergeSha)
}

// proved makes the merge add nothing to a pull request head whose own CI run passed.
func (r *rig) proved() {
	for k, v := range map[string]string{"FAKE_MAIN": mergeSha, "FAKE_SHA": mergeSha, "FAKE_HEAD": prHead, "FAKE_PR_HEAD": prHead, "FAKE_PR_TREE": "t1", "FAKE_MAIN_TREE": "t1", "FAKE_PR_RUN": prRun(prHead, "completed", "success")} {
		r.t.Setenv(k, v)
	}
}

// The pull request's run tested the very files to install: no run on main is asked for, also on a rerun after the merge.
func TestTreeProvedByThePullRequestSkipsMainRun(t *testing.T) {
	for _, state := range []string{"OPEN", "MERGED"} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t)
			r.proved()
			t.Setenv("FAKE_STATE", state)
			r.runs(mergeRun("in_progress", ""))
			out := r.do(0, "DONE")
			r.made("test-full", "install-only") // before the merge, or after it when it was merged already
			if r.count(prRunList) != 1 || r.count("gh run list -R o/r --workflow ci.yml --branch main --event push --commit") != 0 || len(r.sleeps) != 0 || strings.Count(out, prURL) != 1 {
				t.Errorf("sleeps %v\n%s\ncalls:\n%s", r.sleeps, out, strings.Join(r.calls(), "\n"))
			}
			// the fake git answers whatever revisions are asked, so the revisions that decide the skip are checked here
			git := "git -C " + filepath.Join(r.dir, "root") + " "
			for _, call := range []string{
				"rev-parse " + mergeSha + "^2^{commit} " + mergeSha + "^{tree} " + prHead + "^{tree}",
				"merge-base --is-ancestor " + mergeSha + "^1 " + mergeSha + "^2",
			} {
				if !slices.Contains(r.calls(), git+call) {
					t.Errorf("no call %q in:\n%s", git+call, strings.Join(r.calls(), "\n"))
				}
			}
		})
	}
}

// Anything short of that proof waits for the run on main, and one line says why; that run alone then decides.
func TestTreeNotProvedByThePullRequestWaitsOnMain(t *testing.T) {
	for name, c := range map[string]struct {
		env, val string
		prCalls  int
		why      string
	}{
		"trees differ":           {"FAKE_MAIN_TREE", "t2", 0, "differ"},
		"head did not hold main": {"FAKE_HELD_RC", "1", 0, "does not confirm that " + prHead + " already held main"},
		"ancestry unknown":       {"FAKE_HELD_RC", "128", 0, "does not confirm"},
		"main moved on":          {"FAKE_SHA", "abc1234def0000000000000000000000000000ab", 0, "not the merge commit of pr:#7"},
		"merge of another head":  {"FAKE_PR_HEAD", "5555555555555555555555555555555555555555", 0, "not a merge of " + prHead},
		"head unreadable":        {"FAKE_HEAD", "FAIL", 0, "head of the pull request cannot be read"},
		"tree unreadable":        {"FAKE_PR_HEAD", "", 0, "cannot be read"},
		"no run":                 {"FAKE_PR_RUN", "[]", 1, "(no CI run of " + prHead + "): waiting"},
		"head unusable":          {"FAKE_HEAD", "not-a-sha", 0, `gh pr view 7 -R o/r --json headRefOid -q .headRefOid gave no usable answer: "hint: `},
		"run failed":             {"FAKE_PR_RUN", prRun(prHead, "completed", "failure"), 1, "ended failure (" + prURL + ")"},
		"run cancelled":          {"FAKE_PR_RUN", prRun(prHead, "completed", "cancelled"), 1, "ended cancelled (" + prURL + ")"},
		"run pending":            {"FAKE_PR_RUN", prRun(prHead, "in_progress", ""), 1, "not finished"},
		"run of other commit":    {"FAKE_PR_RUN", prRun("4444444444444444444444444444444444444444", "completed", "success"), 5, "gave no usable answer"},
		"call fails":             {"FAKE_PR_RUN", "FAIL", 5, "HTTP 502"},
		"unusable":               {"FAKE_PR_RUN", "not json", 5, "gave no usable answer"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.proved()
			t.Setenv(c.env, c.val)
			if c.env == "FAKE_HEAD" { // an open pull request without a readable head is not merged at all
				t.Setenv("FAKE_STATE", "MERGED")
			}
			r.runs(mergeRun("in_progress", ""), mergeRun("completed", "success"))
			out := r.do(0, "DONE")
			r.made("test-full", "install-only")
			if r.count("gh run list -R o/r --workflow ci.yml --event pull_request") != c.prCalls || r.count(strings.Replace(runList, "9f8e7d6000", mergeSha, 1)) != 2 {
				t.Errorf("calls:\n%s", strings.Join(r.calls(), "\n"))
			}
			if !strings.Contains(out, c.why) || strings.Count(out, "waiting for CI on main") != 1 || !strings.Contains(out, "CI passed on "+mergeSha+": "+ciURL) {
				t.Errorf("want a line with %q:\n%s", c.why, out)
			}
			r.runs(mergeRun("completed", "failure"))
			os.Remove(r.log)
			r.do(2, "MAIN CHECKS FAILED")
			if r.count("horde ") != 0 || slices.ContainsFunc(r.calls(), func(l string) bool { return strings.HasSuffix(l, " install-only") }) {
				t.Errorf("installed:\n%s", strings.Join(r.calls(), "\n"))
			}
		})
	}
}

// A signal while the pull request's run is read proves nothing: the lookup says so itself, and nothing is installed.
func TestInterruptedPullRequestRunLookupIsNoProof(t *testing.T) {
	r := newRig(t)
	r.proved()
	t.Setenv("FAKE_PR_RUN", "FAIL")
	old := ctx
	c, cancel := context.WithCancel(context.Background())
	ctx = c
	t.Cleanup(func() { cancel(); ctx = old })
	sleep = func(time.Duration) { cancel() } // newRig's cleanup restores it
	if why := untestedByPR("root", "o/r", mergeSha, prHead, &strings.Builder{}); why == "" {
		t.Error("an interrupted lookup counts as proof")
	}
	c2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ctx = c2
	sleep = func(time.Duration) { cancel2() }
	r.do(3, "INTERRUPTED")
	r.made("test-full")
}

// A signal during the wait on main is no CI failure: the output says the PR is merged and the last line is INTERRUPTED.
func TestInterruptedMainRunWaitIsNoFailedCheck(t *testing.T) {
	r := newRig(t)
	t.Setenv("FAKE_STATE", "MERGED")
	r.runs(ciRun("in_progress", ""))
	old := ctx
	c, cancel := context.WithCancel(context.Background())
	ctx = c
	t.Cleanup(func() { cancel(); ctx = old })
	sleep = func(time.Duration) { cancel() } // newRig's cleanup restores it
	out := r.do(3, "INTERRUPTED")
	r.made()
	if strings.Contains(out, "MAIN CHECKS FAILED") || !strings.Contains(out, "pr:#7 is merged but not installed; rerun the same command") {
		t.Errorf("%s", out)
	}
}

// The real Makefile: install runs the tests before it builds, install-only does not run them; both build and copy.
func TestMakefileInstallTargets(t *testing.T) {
	for target, tests := range map[string]bool{"install": true, "install-only": false} {
		o, err := exec.Command("make", "-n", "-C", "../..", target).CombinedOutput()
		if err != nil {
			t.Fatalf("make -n %s: %v\n%s", target, err, o)
		}
		out := string(o)
		if strings.Contains(out, "go test") != tests || strings.Index(out, "go test") > strings.Index(out, "go build") || !strings.Contains(out, "go build") || !strings.Contains(out, "installed: ") {
			t.Errorf("make -n %s:\n%s", target, out)
		}
	}
}
