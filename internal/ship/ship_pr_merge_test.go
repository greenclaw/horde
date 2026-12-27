package ship

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// prMergeFakeGH answers the calls of Ship command pr-merge from files in $FAKE, with gh's hint block around every
// answer on both streams, and hands the rest to the fake of the --tasks tests. <name>.err makes a call fail with that text.
const prMergeFakeGH = `hint() { printf 'hint: if you need to wait for this pull request, use this instead of polling:\n    gh event listen --resource x\n'; }
hint; hint >&2
trap 'hint; hint >&2' EXIT
say() {
  echo "gh $all" >> "$FAKE/log"
  if [ -e "$FAKE/$1.err" ]; then cat "$FAKE/$1.err" >&2; exit "$(cat "$FAKE/$1.exit" 2>/dev/null || echo 1)"; fi
  cat "$FAKE/$1"; echo; exit "$(cat "$FAKE/$1.exit" 2>/dev/null || echo 0)"
}
all="$*"
head() { cat "$FAKE/head" 2>/dev/null || git --git-dir="$ORIGIN" rev-parse refs/pull/7/head; }
case "$1 $2" in
"repo view") say repo ;;
"pr checks") say checks ;;
"run list") say runs ;;
"api graphql") say queue ;;
"api "*) say methods ;;
"pr merge") echo "gh $all" >> "$FAKE/log"
  [ "$6" = "$(head)" ] || { echo "Head branch was modified" >&2; exit 1; }
  [ -e "$FAKE/merge.noop" ] || echo MERGED > "$FAKE/state"
  if [ -e "$FAKE/merge.err" ]; then cat "$FAKE/merge.err" >&2; exit 1; fi
  exit 0 ;;
"pr view") case "$5" in
  state*) [ ! -e "$FAKE/state.err" ] || say state
    echo "{\"state\":\"$(cat "$FAKE/state")\",\"headRefOid\":\"$(head)\",\"mergeable\":\"$(cat "$FAKE/mergeable")\"}"; exit 0 ;;
  mergeCommit) echo "{\"mergeCommit\":{\"oid\":\"$(cat "$FAKE/mergecommit")\"}}"; exit 0 ;;
  baseRefName*) [ ! -e "$FAKE/target.err" ] || say target ;;
  esac ;;
esac
`

const (
	greenChecks  = `[{"name":"test","state":"SUCCESS","bucket":"pass","workflow":"ci"},{"name":"docs","state":"SKIPPED","bucket":"skipping","workflow":"ci"}]`
	greenRuns    = `[{"databaseId":1,"status":"completed","conclusion":"success","event":"pull_request","workflowDatabaseId":10,"workflowName":"ci"}]`
	pendingCheck = `[{"name":"test","state":"IN_PROGRESS","bucket":"pending","workflow":"ci"}]`
	pendingRuns  = `[{"databaseId":1,"status":"in_progress","conclusion":"","event":"pull_request","workflowDatabaseId":10,"workflowName":"ci"}]`
)

type files map[string]string

// prMergeRig is an accepted task A in a repository with Ship command pr-merge. The clock is virtual: at runs a change
// of what GitHub answers once the ship has slept that long.
type prMergeRig struct {
	*shipTasksRig
	a       shipTasksItem
	elapsed time.Duration
	at      map[time.Duration]files
}

func newPRMergeRig(t *testing.T) *prMergeRig {
	t.Helper()
	r := &prMergeRig{shipTasksRig: newShipTasksRig(t, "pr-merge"), at: map[time.Duration]files{}}
	r.a = r.task("A", "a1.txt", "a\n")
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\n"+prMergeFakeGH+shipTasksFakeGH)
	r.set(files{
		"repo":    `{"nameWithOwner":"o/r","url":"https://github.com/o/r"}`,
		"queue":   `{"data":{"repository":{"pullRequest":{"isMergeQueueEnabled":false}}}}`,
		"methods": `{"id":1,"allow_merge_commit":true,"allow_squash_merge":true,"allow_rebase_merge":true}`,
		"checks":  greenChecks, "runs": greenRuns, "state": "OPEN", "mergeable": "MERGEABLE",
	})
	start := time.Now()
	oldNow, oldSleep := ShipNow, ShipSleep
	t.Cleanup(func() { ShipNow, ShipSleep = oldNow, oldSleep })
	ShipNow = func() time.Time { return start.Add(r.elapsed) }
	ShipSleep = func(d time.Duration) {
		if d <= 0 {
			t.Fatalf("slept %s", d)
		}
		r.elapsed += d
		for _, when := range slices.Sorted(maps.Keys(r.at)) {
			if when <= r.elapsed {
				r.set(r.at[when])
				delete(r.at, when)
			}
		}
	}
	return r
}

// set writes what the fake gh answers; the value "-" removes the file.
func (r *prMergeRig) set(f files) {
	r.t.Helper()
	for name, text := range f {
		if text == "-" {
			_ = os.Remove(filepath.Join(r.fake, name))
			continue
		}
		testkit.Write(r.t, filepath.Join(r.fake, name), text)
	}
}

func (r *prMergeRig) merges() (calls []string) {
	data, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "gh pr merge ") {
			calls = append(calls, line)
		}
	}
	return calls
}

func (r *prMergeRig) record(dir string) (rec ShipRecord) {
	r.t.Helper()
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(dir, "ship.json"))), &rec); err != nil {
		r.t.Fatal(err)
	}
	return rec
}

func (r *prMergeRig) cleaned() bool {
	_, err := os.Stat(r.a.tree)
	return os.IsNotExist(err) && testkit.Git(r.t, r.main, "branch", "--list", "task/A") == ""
}

// shipped: DONE once and last, one merge at the accepted head by method, the record ok, the task cleaned up, the
// branch on origin left as every ship command leaves it.
func (r *prMergeRig) shipped(method string, code int, stdout, stderr string) {
	r.t.Helper()
	if code != 0 || !strings.HasSuffix(stdout, "done: ok\nDONE\n") || strings.Count(stdout, "DONE") != 1 {
		r.t.Errorf("%d\n%s\n%s", code, stdout, stderr)
	}
	want := []string{"gh pr merge 7 --" + method + " --match-head-commit " + r.a.head}
	if method == "" {
		want = nil
	}
	if got := r.merges(); !slices.Equal(got, want) {
		r.t.Errorf("merge calls %q, want %q", got, want)
	}
	if !r.cleaned() {
		r.t.Errorf("not cleaned up:\n%s", stdout)
	}
	if rec := r.record(r.a.dir); !rec.OK || rec.PR != 7 || rec.PRHead != r.a.head || rec.Command != "pr-merge" {
		r.t.Errorf("ship.json %+v", rec)
	}
	if r.originRef("refs/heads/task/A") != r.a.head {
		r.t.Error("the branch on origin was touched")
	}
}

func TestPRMergeMergesTheAcceptedHeadOnceAndCleansUp(t *testing.T) {
	r := newPRMergeRig(t)
	code, stdout, stderr := runShip(r.a.dir)
	r.shipped("merge", code, stdout, stderr)
	if r.elapsed < 30*time.Second {
		t.Errorf("merged after %s: one reading of the checks is not enough", r.elapsed)
	}
}

func TestPRMergeWaitsForPendingChecks(t *testing.T) {
	r := newPRMergeRig(t)
	r.set(files{"checks": pendingCheck, "checks.exit": "8", "runs": pendingRuns})
	r.at[10*time.Minute] = files{"checks": greenChecks, "checks.exit": "-", "runs": greenRuns}
	code, stdout, stderr := runShip(r.a.dir)
	r.shipped("merge", code, stdout, stderr)
	if n := strings.Count(stdout, "waiting for"); n < 9 || n > 13 {
		t.Errorf("%d waiting lines in ten minutes:\n%s", n, stdout)
	}
}

// Queued runs promise a check: the five minutes without one count only when nothing is pending.
func TestPRMergeWaitsForQueuedRunsWithoutAPRCheck(t *testing.T) {
	r := newPRMergeRig(t)
	r.set(files{"checks.err": "no checks reported on the 'task/A' branch", "runs": pendingRuns})
	r.at[8*time.Minute] = files{"checks.err": "-", "runs": greenRuns}
	code, stdout, stderr := runShip(r.a.dir)
	r.shipped("merge", code, stdout, stderr)
}

func TestPRMergeSurvivesUnreadableAnswers(t *testing.T) {
	r := newPRMergeRig(t)
	r.set(files{"checks.err": "HTTP 502", "runs": "not json"})
	r.at[50*time.Second] = files{"checks.err": "-", "runs": greenRuns}
	code, stdout, stderr := runShip(r.a.dir)
	r.shipped("merge", code, stdout, stderr)
}

func TestPRMergeMethodFollowsTheRepository(t *testing.T) {
	for method, answer := range map[string]string{
		"squash": `{"allow_merge_commit":false,"allow_squash_merge":true,"allow_rebase_merge":true}`,
		"rebase": `{"allow_merge_commit":false,"allow_squash_merge":false,"allow_rebase_merge":true}`,
	} {
		r := newPRMergeRig(t)
		r.set(files{"methods": answer})
		code, stdout, stderr := runShip(r.a.dir)
		r.shipped(method, code, stdout, stderr)
	}
}

func TestPRMergeStopsAndMergesNothing(t *testing.T) {
	const second = `,{"name":"slow","state":"X","bucket":"BUCKET","workflow":"late"}]`
	late := func(bucket string) string {
		return strings.TrimSuffix(greenChecks, "]") + strings.Replace(second, "BUCKET", bucket, 1)
	}
	lateRun := func(status, conclusion string) string {
		return strings.TrimSuffix(greenRuns, "]") + `,{"databaseId":2,"status":"` + status + `","conclusion":"` + conclusion + `","event":"push","workflowDatabaseId":11,"workflowName":"late"}]`
	}
	other := strings.Repeat("d", 40)
	for name, c := range map[string]struct {
		set  files
		at   map[time.Duration]files
		code int
		want string
	}{
		"failed check":    {files{"checks": late("fail"), "checks.exit": "1"}, nil, 2, `"slow"`},
		"cancelled check": {files{"checks": late("cancel"), "checks.exit": "1"}, nil, 2, `"slow"`},
		"every check skipped": {files{"checks": `[{"name":"docs","state":"SKIPPED","bucket":"skipping","workflow":"ci"}]`}, nil, 3,
			"none passed"},
		"second check registers late and fails": {nil, map[time.Duration]files{
			20 * time.Second: {"checks": late("pending"), "checks.exit": "8", "runs": lateRun("in_progress", "")},
			5 * time.Minute:  {"checks": late("fail"), "checks.exit": "1", "runs": lateRun("completed", "failure")}}, 2, `"slow"`},
		"late run without a check fails to start": {nil, map[time.Duration]files{
			20 * time.Second: {"runs": lateRun("queued", "")}, 3 * time.Minute: {"runs": lateRun("completed", "startup_failure")}}, 2, `"late"`},
		"run never completes, no check": {files{"checks.err": "no checks reported on the 'task/A' branch", "runs": pendingRuns}, nil, 3, "after 1h0m0s"},
		"no checks reported":            {files{"checks.err": "no checks reported on the 'task/A' branch", "runs": "[]"}, nil, 3, "a ship command of its own"},
		"check fails while the target is asked again": {nil, map[time.Duration]files{
			20 * time.Second: {"target.err": "HTTP 502"}, 45 * time.Second: {"target.err": "-", "checks": late("fail"), "checks.exit": "1"}}, 2, `"slow"`},
		"checks unreadable":            {files{"checks": "not json"}, nil, 3, "gh pr checks 7"},
		"checks call fails":            {files{"checks.err": "HTTP 502"}, nil, 3, "HTTP 502"},
		"no-checks text, another exit": {files{"checks.err": "no checks reported", "checks.exit": "4"}, nil, 3, "no usable answer"},
		"green text of a failed call":  {files{"checks.exit": "1"}, nil, 3, "no usable answer"},
		"unknown bucket":               {files{"checks": late("new")}, nil, 3, "no usable answer"},
		"runs unreadable":              {files{"runs": "not json"}, nil, 3, "gh run list"},
		"runs call fails":              {files{"runs.err": "HTTP 403"}, nil, 3, "HTTP 403"},
		"head moved":                   {nil, map[time.Duration]files{20 * time.Second: {"head": other}}, 2, other},
		"merged by hand at another head": {nil, map[time.Duration]files{20 * time.Second: {"head": other, "state": "MERGED"}}, 2,
			"is merged at head " + other},
		"closed":                      {files{"state": "CLOSED"}, nil, 2, "closed"},
		"conflicts":                   {files{"mergeable": "CONFLICTING"}, nil, 3, "conflicts with its base"},
		"state unreadable":            {files{"state.err": "HTTP 502"}, nil, 3, "HTTP 502"},
		"wrong target":                {nil, map[time.Duration]files{20 * time.Second: {"pr7.base": "other"}}, 2, "targets other, not main"},
		"target unreadable":           {nil, map[time.Duration]files{20 * time.Second: {"target.err": "HTTP 502"}}, 3, "HTTP 502"},
		"merge queue":                 {files{"queue": `{"data":{"repository":{"pullRequest":{"isMergeQueueEnabled":true}}}}`}, nil, 2, "merge queue"},
		"merge queue turned on later": {nil, map[time.Duration]files{20 * time.Second: {"queue": `{"data":{"repository":{"pullRequest":{"isMergeQueueEnabled":true}}}}`}}, 2, "merge queue"},
		"merge queue unreadable":      {files{"queue": `{"data":{"repository":{"pullRequest":null}}}`}, nil, 3, "merge queue"},
		"no method readable":          {files{"methods": `{"id":1}`}, nil, 3, "merge method"},
		"no method allowed":           {files{"methods": `{"allow_merge_commit":false,"allow_squash_merge":false,"allow_rebase_merge":false}`}, nil, 2, "merge method"},
		"repository unreadable":       {files{"repo": "{}"}, nil, 3, "gh repo view"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPRMergeRig(t)
			r.set(c.set)
			if c.at != nil {
				r.at = c.at
			}
			code, stdout, stderr := runShip(r.a.dir)
			if code != c.code || !strings.Contains(stdout, c.want) || !strings.Contains(stdout, "nothing merged") || strings.Contains(stdout, "DONE") {
				t.Errorf("%d, want %d and %q\n%s\n%s", code, c.code, c.want, stdout, stderr)
			}
			if got := r.merges(); len(got) > 0 {
				t.Errorf("merged: %q", got)
			}
			if r.cleaned() || r.elapsed > time.Hour {
				t.Errorf("cleaned up %v after %s", r.cleaned(), r.elapsed)
			}
			if rec := r.record(r.a.dir); rec.OK || rec.Exit != c.code {
				t.Errorf("ship.json %+v", rec)
			}
			if name == "no checks reported" && r.elapsed < 5*time.Minute {
				t.Errorf("gave up after %s", r.elapsed)
			}
		})
	}
}

// The reply of the merge call is lost but GitHub merged: the state decides, and nothing is merged twice.
func TestPRMergeLostReplyGoesOn(t *testing.T) {
	r := newPRMergeRig(t)
	r.set(files{"merge.err": "connection reset"})
	code, stdout, stderr := runShip(r.a.dir)
	r.shipped("merge", code, stdout, stderr)
}

func TestPRMergeStillOpenAfterTheCall(t *testing.T) {
	for name, c := range map[string]struct {
		set  files
		want string
	}{
		"accepted by gh":    {files{"merge.noop": ""}, "queued"},
		"outcome unknown":   {files{"merge.noop": "", "merge.err": "connection reset\n"}, "pr-merge: the merge call failed: gh pr merge 7: connection reset; "},
		"refused by gh":     {files{"merge.noop": "", "merge.err": "X Pull request o/r#7 is not mergeable: the base branch policy prohibits the merge."}, "pr-merge: GitHub refused the merge: gh pr merge 7: X Pull request o/r#7 is not mergeable"},
		"refused by GitHub": {files{"merge.noop": "", "merge.err": "GraphQL: Head branch was modified. (mergePullRequest)"}, "pr-merge: GitHub refused the merge: gh pr merge 7: GraphQL: Head branch"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPRMergeRig(t)
			r.set(c.set)
			code, stdout, stderr := runShip(r.a.dir)
			if code != 2 || !strings.Contains(stdout, c.want) || strings.Contains(stdout, "may be queued") == strings.HasPrefix(name, "refused") || strings.Contains(stdout, "nothing merged") || strings.Contains(stdout, "DONE") {
				t.Errorf("%d\n%s\n%s", code, stdout, stderr)
			}
			if len(r.merges()) != 1 || r.cleaned() {
				t.Errorf("merge calls %q, cleaned up %v", r.merges(), r.cleaned())
			}
		})
	}
}

// The state cannot be read after the merge call; the next run finds the pull request merged and only cleans up.
func TestPRMergeSecondRunOnAMergedPullRequest(t *testing.T) {
	r := newPRMergeRig(t)
	script := testkit.Read(t, filepath.Join(r.bin, "gh"))
	testkit.Executable(t, filepath.Join(r.bin, "gh"), strings.Replace(script, "echo MERGED > \"$FAKE/state\"", "{ echo MERGED > \"$FAKE/state\"; echo gone > \"$FAKE/state.err\"; }", 1))
	code, stdout, stderr := runShip(r.a.dir)
	if code != 2 || !strings.Contains(stdout, "unknown") || strings.Contains(stdout, "nothing merged") || r.cleaned() {
		t.Fatalf("%d\n%s\n%s", code, stdout, stderr)
	}
	r.set(files{"state.err": "-", "log": "", "checks": "not json"})
	code, stdout, stderr = runShip(r.a.dir, "7")
	r.shipped("", code, stdout, stderr)
}

// The Base branch the pull request went into is gone by the second run, so the effective base is main: the clean-up runs
// only when main holds the merge commit, else horde done is named.
func TestPRMergeSecondRunAfterTheBaseIsGone(t *testing.T) {
	for _, proven := range []bool{true, false} {
		r := baseGoneRig(t)
		commit := r.a.head
		if proven {
			commit = r.start
		}
		r.set(files{"mergecommit": commit})
		code, stdout, stderr := runShip(r.a.dir, "7")
		if !strings.Contains(stderr, "base: rel is gone from origin") || len(r.merges()) > 0 {
			t.Errorf("merges %q: %s", r.merges(), stderr)
		}
		if proven && (code != 0 || !r.cleaned() || !strings.Contains(stdout, "done: ok\n") || !strings.HasSuffix(stdout, "\nDONE\n")) {
			t.Errorf("%d\n%s", code, stdout)
		}
		if !proven && (code != 2 || r.cleaned() || !strings.Contains(stdout, "run horde done") || strings.Contains(stdout, "nothing merged")) {
			t.Errorf("%d\n%s", code, stdout)
		}
	}
}

// baseGoneRig is a task shipped with --keep into rel, which origin has deleted since.
func baseGoneRig(t *testing.T) *prMergeRig {
	r := newPRMergeRig(t)
	testkit.Git(t, r.main, "push", "-q", "origin", "main:refs/heads/rel")
	brief := filepath.Join(r.a.dir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main", "Base: rel", 1))
	if code, stdout, stderr := runShip("--keep", r.a.dir); code != 0 || r.cleaned() {
		t.Fatalf("%d\n%s\n%s", code, stdout, stderr)
	}
	testkit.Git(t, r.origin, "update-ref", "-d", "refs/heads/rel")
	r.set(files{"log": ""})
	return r
}

// A task stacked on one that shipped into rel went there too, and rel has been merged and deleted since: the second run
// on the merged pull request still cleans up.
func TestPRMergeSecondRunOfAStackedTaskAfterTheBaseIsGone(t *testing.T) {
	r := newPRMergeRig(t)
	testkit.Git(t, r.main, "push", "-q", "origin", "main:refs/heads/rel")
	parent := filepath.Join(filepath.Dir(r.a.dir), "P")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(parent, "brief.md"), "# Task P: x\nBase: rel @ "+r.start+"\n")
	testkit.Write(t, filepath.Join(parent, "ship.json"), `{"pr":3,"ok":true,"pr_head":"`+r.start+`","head":"`+r.start+`"}`)
	brief := filepath.Join(r.a.dir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @", "Base: task/P @", 1))
	if code, stdout, stderr := runShip("--keep", r.a.dir); code != 0 || r.cleaned() || testkit.Read(t, filepath.Join(r.fake, "pr7.base")) != "rel" {
		t.Fatalf("%d\n%s\n%s", code, stdout, stderr)
	}
	testkit.Git(t, r.origin, "update-ref", "refs/heads/main", r.a.head)
	testkit.Git(t, r.origin, "update-ref", "-d", "refs/heads/rel")
	r.set(files{"log": "", "mergecommit": r.a.head})
	code, stdout, stderr := runShip(r.a.dir, "7")
	if !strings.Contains(stderr, "base: rel is gone from origin") {
		t.Errorf("the base is not gone: %s", stderr)
	}
	r.shipped("", code, stdout, stderr)
}

// What the stop check did not record as committed was accepted by nobody: refused before the push and with a number.
func TestPRMergeRefusesAnUncommittedStopCheck(t *testing.T) {
	const unknown = "what Ship command pr-merge would merge is unknown; the executor must claim completion again"
	for _, change := range [][4]string{
		{`"dirty":false`, `"dirty":true`, "session", unknown}, {`"dirty":false`, `"dirty":true`, "subagent", unknown},
		{`"head":"`, `"was":"`, "session", "what was accepted is unknown"}, {`"head":"`, `"was":"`, "subagent", unknown}, // the head rule is off for a subagent
	} {
		r := newPRMergeRig(t)
		path, brief := filepath.Join(r.a.dir, "stop-check.json"), filepath.Join(r.a.dir, "brief.md")
		testkit.Write(t, path, strings.Replace(testkit.Read(t, path), change[0], change[1], 1))
		testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Mode: session", "Mode: "+change[2], 1))
		for _, args := range [][]string{{r.a.dir}, {"--check", r.a.dir}, {r.a.dir, "7"}} {
			code, stdout, stderr := runShip(args...)
			if code != 1 || !strings.Contains(stdout, change[3]) {
				t.Errorf("%s %s %q: %d\n%s\n%s", change[1], change[2], args, code, stdout, stderr)
			}
		}
		if len(r.merges()) > 0 || r.originRef("refs/heads/task/A") != "" {
			t.Error("merged or pushed")
		}
	}
}

func TestPRMergeRefusesNoTask(t *testing.T) {
	r := newPRMergeRig(t)
	t.Chdir(r.main)
	code, stdout, stderr := runShip("--no-task", "7")
	if code != 1 || !strings.Contains(stderr, "nobody accepted") || len(r.merges()) > 0 {
		t.Errorf("%d\n%s\n%s", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(r.main, ".horde", "ships")); err == nil {
		t.Error("a record was written")
	}
}

func TestPRMergeShipsAnIntegrationPullRequest(t *testing.T) {
	r := newPRMergeRig(t)
	b := r.task("B", "b1.txt", "b\n")
	if code, stdout, stderr := runShip("--tasks", r.a.dir, b.dir); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, stdout, stderr)
	}
	head := r.originRef("refs/pull/7/head")
	args := []string{"--tasks", r.a.dir, b.dir, "7", "--review", testkit.ReviewFile(t, "ok\n"), "--head", head[:12]}
	r.at[20*time.Second] = files{"pr7.base": "other"}
	if code, stdout, _ := runShip(args...); code != 2 || !strings.Contains(stdout, "targets other, not main") || len(r.merges()) > 0 {
		t.Fatalf("wrong target: %d\n%s", code, stdout)
	}
	r.set(files{"pr7.base": "main"})
	code, stdout, stderr := runShip(args...)
	if code != 0 || !strings.HasSuffix(stdout, "\nDONE\n") || !slices.Equal(r.merges(), []string{"gh pr merge 7 --merge --match-head-commit " + head}) || !r.cleaned() {
		t.Errorf("%d %q\n%s\n%s", code, r.merges(), stdout, stderr)
	}
	if rec := r.record(b.dir); !rec.OK || rec.PRHead != head {
		t.Errorf("ship.json of B %+v", rec)
	}
}

func (r *prMergeRig) profile(line string) {
	r.t.Helper()
	path := filepath.Join(r.main, ".horde", "profile.md")
	testkit.Write(r.t, path, testkit.Read(r.t, path)+line+"\n")
}

// GitHub says merged, then the target cannot be read: never "nothing merged".
func TestPRMergeMergedButTheTargetIsUnreadable(t *testing.T) {
	merged := files{"state": "MERGED", "target.err": "HTTP 502"}
	for name, at := range map[string]time.Duration{"before the run": 0, "by hand during the wait": 20 * time.Second} {
		r := newPRMergeRig(t)
		if at == 0 {
			r.set(merged)
		} else {
			r.at[at] = merged
		}
		code, stdout, stderr := runShip(r.a.dir)
		if code != 3 || !strings.Contains(stdout, "HTTP 502") || !strings.Contains(stdout, "; pr:#7 is merged: run horde ship again") || strings.Contains(stdout, "nothing merged") || r.cleaned() {
			t.Errorf("%s: %d\n%s\n%s", name, code, stdout, stderr)
		}
	}
}

// The lead merged the base in after acceptance and the state after the merge was lost: base holds the head, so what the
// lead's merges brought in cannot be told any more; a merged pull request ends with horde done, not with a new claim.
func TestPRMergeSecondRunAfterABaseMergeNamesHordeDone(t *testing.T) {
	r := newPRMergeRig(t)
	r.profile("Post-accept paths: docs/**")
	base := r.commit(r.main, "base.txt", "base\n", "advance main")
	testkit.Git(t, r.main, "push", "-q", "origin", base+":refs/heads/main")
	testkit.Git(t, r.a.tree, "merge", "-q", "--no-ff", "-m", "merge main", base)
	r.at[20*time.Second] = files{"state.err": "HTTP 502"}
	if code, stdout, stderr := runShip(r.a.dir); code != 3 || r.cleaned() {
		t.Fatalf("%d\n%s\n%s", code, stdout, stderr)
	}
	testkit.Git(t, r.origin, "update-ref", "refs/heads/main", "refs/pull/7/head")
	const again = "the executor must claim completion again"
	for _, c := range []struct {
		set       files
		done, new bool
	}{
		{files{"state.err": "-", "state": "MERGED", "pr7.state": "MERGED"}, true, false},
		{files{"head": strings.Repeat("d", 40)}, false, true},
		{files{"head": "-", "state": "OPEN"}, false, true},
		{files{"state.err": "HTTP 502"}, true, true},
	} {
		r.set(c.set)
		for _, args := range [][]string{{r.a.dir, "7"}, {r.a.dir}} {
			code, stdout, stderr := runShip(args...)
			if code != 1 || strings.Contains(stdout, "horde done "+r.a.dir) != c.done || strings.Contains(stdout, again) != c.new {
				t.Errorf("%v %q: %d\n%s\n%s", c.set, args, code, stdout, stderr)
			}
			if c.done && !strings.HasSuffix(strings.TrimRight(stdout, ")\n"), "horde done "+r.a.dir) {
				t.Errorf("horde done is not the last word:\n%s", stdout)
			}
		}
	}
}

func (r *prMergeRig) leadCheck(dir, check, result, head string, ts time.Time) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "preship"), 0o755); err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(dir, "preship", check+".json"), testkit.JsonLine(r.t, gate.PreshipRecord{Check: check, Result: result, Head: head, TS: ts.UTC().Format(time.RFC3339)}))
}

// pr-merge runs no script that could read the lead checks' records: horde ship refuses without a pass, in every form
// and before the push.
func TestPRMergeNeedsTheLeadChecks(t *testing.T) {
	for name, setup := range map[string]func(r *prMergeRig){
		"profile": func(r *prMergeRig) { r.profile("Lead checks before ship: smoke") },
		"brief": func(r *prMergeRig) {
			path := filepath.Join(r.a.dir, "brief.md")
			testkit.Write(r.t, path, strings.Replace(testkit.Read(r.t, path), "Live smoke:         none", "Live smoke:         lead before ship", 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPRMergeRig(t)
			setup(r)
			refused := func(why string) {
				t.Helper()
				for _, args := range [][]string{{r.a.dir}, {"--check", r.a.dir}, {r.a.dir, "7"}} {
					code, stdout, stderr := runShip(args...)
					if code != 1 || !strings.Contains(stdout, why) || !strings.Contains(stdout, "horde gate --record smoke "+r.a.dir+" pass|fail") {
						t.Errorf("%q: %d, want %q\n%s\n%s", args, code, why, stdout, stderr)
					}
				}
				if len(r.merges()) > 0 || r.cleaned() {
					t.Error("merged")
				}
			}
			// the pull request of the form with a number
			testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
			testkit.Git(t, r.origin, "update-ref", "refs/pull/7/head", r.a.head)
			r.set(files{"pr7.branch": "task/A", "pr7.base": "main", "pr7.title": "t"})
			refused("no result recorded")
			r.leadCheck(r.a.dir, "smoke", "fail", r.a.head, time.Now())
			refused("its record says \"fail\"")
			r.leadCheck(r.a.dir, "smoke", "pass", r.start, time.Now())
			refused("not the head")
			r.leadCheck(r.a.dir, "smoke", "pass", r.a.head, time.Now())
			code, stdout, stderr := runShip(r.a.dir)
			r.shipped("merge", code, stdout, stderr)
		})
	}
}

// A pass carries over Post-accept commits as in the gate: smoke always, docs only when recorded after them.
func TestPRMergeLeadChecksAfterPostAcceptCommits(t *testing.T) {
	for _, c := range []struct {
		check string
		age   time.Duration
		ok    bool
	}{{"smoke", time.Hour, true}, {"docs", time.Hour, false}, {"docs", -time.Hour, true}} {
		r := newPRMergeRig(t)
		r.profile("Post-accept paths: docs/**\nLead checks before ship: " + c.check)
		r.commit(r.a.tree, "docs/a.md", "a\n", "docs")
		r.leadCheck(r.a.dir, c.check, "pass", r.a.head, time.Now().Add(-c.age))
		code, stdout, stderr := runShip(r.a.dir)
		if (code == 0) != c.ok || r.cleaned() != c.ok {
			t.Errorf("%+v: %d\n%s\n%s", c, code, stdout, stderr)
		}
	}
}

func TestPRMergeIntegrationNeedsTheLeadChecksOfEveryTask(t *testing.T) {
	r := newPRMergeRig(t)
	r.profile("Lead checks before ship: smoke")
	b := r.task("B", "b1.txt", "b\n")
	if code, stdout, stderr := runShip("--tasks", r.a.dir, b.dir); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, stdout, stderr)
	}
	args := []string{"--tasks", r.a.dir, b.dir, "7", "--review", testkit.ReviewFile(t, "ok\n"), "--head", r.originRef("refs/pull/7/head")}
	r.leadCheck(r.a.dir, "smoke", "pass", r.a.head, time.Now())
	if code, stdout, _ := runShip(args...); code != 1 || !strings.Contains(stdout, "horde gate --record smoke "+b.dir) || strings.Contains(stdout, r.a.dir) || len(r.merges()) > 0 {
		t.Fatalf("%d\n%s", code, stdout)
	}
	r.leadCheck(b.dir, "smoke", "pass", b.head, time.Now())
	if code, stdout, stderr := runShip(args...); code != 0 || !r.cleaned() {
		t.Errorf("%d\n%s\n%s", code, stdout, stderr)
	}
}

// The lead merged the base in after acceptance: horde gate --record takes no result there, so a missing pass asks for a
// new claim, not for that command; a pass made on the claimed head ships, and horde says where it was made.
func TestPRMergeLeadChecksAfterABaseMerge(t *testing.T) {
	r := newPRMergeRig(t)
	r.profile("Post-accept paths: docs/**\nLead checks before ship: smoke, docs")
	base := r.commit(r.main, "base.txt", "base\n", "advance main")
	testkit.Git(t, r.main, "push", "-q", "origin", base+":refs/heads/main")
	testkit.Git(t, r.a.tree, "merge", "-q", "--no-ff", "-m", "merge main", base)
	head := testkit.Git(t, r.a.tree, "rev-parse", "HEAD")
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
	testkit.Git(t, r.origin, "update-ref", "refs/pull/7/head", head)
	r.set(files{"pr7.branch": "task/A", "pr7.base": "main", "pr7.title": "t"})
	forms := [][]string{{r.a.dir}, {"--check", r.a.dir}, {r.a.dir, "7"}}
	for _, args := range forms {
		code, stdout, stderr := runShip(args...)
		if code != 1 || strings.Count(stdout, "the executor must claim completion again on that head") != 2 || strings.Contains(stdout, "pass|fail") || len(r.merges()) > 0 {
			t.Errorf("%q: %d\n%s\n%s", args, code, stdout, stderr)
		}
	}
	r.leadCheck(r.a.dir, "smoke", "pass", r.a.head, time.Now())
	r.leadCheck(r.a.dir, "docs", "pass", r.a.head, time.Now())
	for _, args := range [][]string{forms[1], forms[0]} {
		code, stdout, stderr := runShip(args...)
		for _, c := range []string{"smoke", "docs"} {
			note := "lead check " + c + ": its pass was made on " + r.a.head[:7] + ", not on the head " + head[:7] + " (it did not see the base merged in since)\n"
			if code != 0 || strings.Count(stdout, note) != 1 {
				t.Errorf("%q: %d, want once %q\n%s\n%s", args, code, note, stdout, stderr)
			}
		}
	}
	if len(r.merges()) != 1 || !r.cleaned() {
		t.Errorf("merges %q", r.merges())
	}
}

// A task closed while pr-merge waits for checks must not be merged.
func TestPRMergeRefusesClosedDuringWait(t *testing.T) {
	r := newPRMergeRig(t)
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
	testkit.Git(t, r.origin, "update-ref", "refs/pull/7/head", r.a.head)
	r.set(files{"pr7.branch": "task/A", "pr7.base": "main", "pr7.title": "t"})
	closedPath := filepath.Join(r.a.dir, "closed.json")
	origSleep := ShipSleep
	t.Cleanup(func() { ShipSleep = origSleep })
	ShipSleep = func(d time.Duration) {
		origSleep(d)
		testkit.Write(t, closedPath, `{"reason":"closed during checks"}`)
	}
	code, stdout, stderr := runShip("--keep", r.a.dir, "7")
	if code == 0 || len(r.merges()) > 0 || !strings.Contains(stdout, "closed during checks") || !strings.Contains(stdout, "remove "+closedPath) {
		t.Fatalf("pr-merge merged a task closed during wait (code=%d merges=%q stdout=%q stderr=%q)", code, r.merges(), stdout, stderr)
	}
}

// If a lead check's record turns to fail during CarryLeadChecks' git call, pr-merge must refuse instead of merging over it.
func TestPRMergeRefusesLeadCheckFailedDuringCarry(t *testing.T) {
	r := newPRMergeRig(t)
	r.profile("Lead checks before ship: smoke\nPost-accept paths: docs/**")
	if err := os.MkdirAll(filepath.Join(r.a.tree, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.a.tree, "docs", "n.md"), "note\n")
	testkit.Git(t, r.a.tree, "add", "docs/n.md")
	testkit.Git(t, r.a.tree, "commit", "-q", "-m", "docs")
	h2 := testkit.Git(t, r.a.tree, "rev-parse", "HEAD")
	r.leadCheck(r.a.dir, "smoke", "pass", r.a.head, time.Now())
	r.a.head = h2
	testkit.Write(t, filepath.Join(r.a.dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{
		OK: true, Head: h2, Tree: r.a.tree, ReportSHA256: report.FileSum(filepath.Join(r.a.dir, "report.json")),
		CheckedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}))
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
	testkit.Git(t, r.origin, "update-ref", "refs/pull/7/head", h2)
	r.set(files{"pr7.branch": "task/A", "pr7.base": "main", "pr7.title": "t"})

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	preshipPath := filepath.Join(r.a.dir, "preship", "smoke.json")
	failJSON := testkit.JsonLine(t, gate.PreshipRecord{Check: "smoke", Result: "fail", Head: h2, TS: time.Now().UTC().Format(time.RFC3339)})
	bin := t.TempDir()
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("PRESHIP_PATH", preshipPath)
	t.Setenv("FAIL_JSON", failJSON)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// CarryLeadChecks calls git rev-list after leadCheckRefusals already passed.
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\n"+
		"if [ \"$1\" = \"-C\" ] && [ \"$3\" = \"rev-list\" ] && [ ! -e \"$PRESHIP_PATH.flipped\" ]; then\n"+
		"  : > \"$PRESHIP_PATH.flipped\"\n"+
		"  printf '%s\\n' \"$FAIL_JSON\" > \"$PRESHIP_PATH\"\n"+
		"fi\n"+
		"exec \"$REAL_GIT\" \"$@\"\n")

	code, stdout, stderr := runShip("--keep", r.a.dir, "7")
	if code == 0 || len(r.merges()) > 0 || !strings.Contains(stdout, `its record says "fail"`) {
		t.Fatalf("pr-merge merged over a fail recorded during CarryLeadChecks (code=%d merges=%q stdout=%q stderr=%q)", code, r.merges(), stdout, stderr)
	}
}

// A lead check turned to fail while pr-merge waits for PR checks must refuse the merge.
func TestPRMergeRefusesLeadCheckFailedDuringWait(t *testing.T) {
	r := newPRMergeRig(t)
	r.profile("Lead checks before ship: smoke")
	r.leadCheck(r.a.dir, "smoke", "pass", r.a.head, time.Now())
	testkit.Git(t, r.main, "push", "-q", "origin", "task/A")
	testkit.Git(t, r.origin, "update-ref", "refs/pull/7/head", r.a.head)
	r.set(files{"pr7.branch": "task/A", "pr7.base": "main", "pr7.title": "t"})
	origSleep := ShipSleep
	t.Cleanup(func() { ShipSleep = origSleep })
	ShipSleep = func(d time.Duration) {
		origSleep(d)
		r.leadCheck(r.a.dir, "smoke", "fail", r.a.head, time.Now())
	}
	code, stdout, stderr := runShip("--keep", r.a.dir, "7")
	if code == 0 || len(r.merges()) > 0 || !strings.Contains(stdout, `its record says "fail"`) {
		t.Fatalf("pr-merge merged over a fail recorded during wait (code=%d merges=%q stdout=%q stderr=%q)", code, r.merges(), stdout, stderr)
	}
}
