package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ghHint is the block gh 2.106 prints on stderr beside its answer when it runs under an agent (CLAUDECODE or
// AI_AGENT set), as seen 2026-12-09. The fake gh prints $GH_HINT before and after its answer on stdout and stderr both,
// so a parser that read either stream raw, or stdout past its JSON document, would take it as data.
const ghHint = "hint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, use this instead of polling:\n    gh event listen --resource https://github.com/o/r/pull/7 --event com.github.pull_request.review.submitted.v1,com.github.pull_request.state.changed.v1\n  - It prints the first event as a JSON line on stdout and exits; run it again to wait for the next one.\n  - Add `--timeout` to stop waiting after a while, for example `--timeout 30m`; it then exits with status 8.\n  - Events carry no details; read the pull request to see what changed.\n  - It misses changes made before it starts, so read the pull request once it is running.\n  - See `gh event listen --help` for other event types.\n  - Event subscriptions are in preview and may not be enabled for your account."

// ghHintSh is the fake gh's first line: the hint block around everything the fake prints, also on a non-zero exit.
const ghHintSh = `[ -z "$GH_HINT" ] || { printf '%s\n' "$GH_HINT"; printf '%s\n' "$GH_HINT" >&2; trap 'printf "%s\n" "$GH_HINT"; printf "%s\n" "$GH_HINT" >&2' EXIT; }
`

// Every ship, done and queue rig runs with the hint block; these tests compare a path with and without it.
func TestGhHintBlockChangesNothingForDone(t *testing.T) {
	for _, variant := range []string{"plain", "hint"} {
		t.Run(variant, func(t *testing.T) {
			r := newDoneRig(t)
			if variant == "plain" {
				t.Setenv("GH_HINT", "")
			}
			r.shipped(7)
			if code, out := horde(t, "done", r.task); code != 0 || lastOf(out) != "done: ok" || r.hasTree() || r.hasBranch() {
				t.Fatalf("%d tree %v branch %v\n%s", code, r.hasTree(), r.hasBranch(), out)
			}
		})
	}
}

func TestGhHintBlockChangesNothingForShipWithoutNumber(t *testing.T) {
	for _, variant := range []string{"plain", "hint"} {
		t.Run(variant, func(t *testing.T) {
			r := newQueueRig(t, queueShip)
			if variant == "plain" {
				t.Setenv("GH_HINT", "")
			}
			a := r.task("A", "a1.txt", "a\n")
			code, out := horde(t, "ship", a.dir)
			if code != 0 || lastOf(out) != "DONE" || r.ran() != 1 {
				t.Fatalf("%d %s", code, out)
			}
			if m := readShip(t, filepath.Join(a.dir, "ship.json")); m["pr"] != float64(7) || m["pr_head"] != a.head {
				t.Errorf("%v", m)
			}
		})
	}
}

func TestGhHintBlockChangesNothingForShipTasks(t *testing.T) {
	for _, variant := range []string{"plain", "hint"} {
		t.Run(variant, func(t *testing.T) {
			r := newQueueRig(t, queueShip)
			if variant == "plain" {
				t.Setenv("GH_HINT", "")
			}
			a, b, head, review := built(t, r)
			if code, out := shipBoth(t, a, b, head[:7], review); code != 0 || lastOf(out) != "DONE" || r.ran() != 1 {
				t.Fatalf("%d ran %d\n%s", code, r.ran(), out)
			}
		})
	}
}

func TestGhHintBlockChangesNothingForShipWithNumber(t *testing.T) {
	for _, variant := range []string{"plain", "hint"} {
		t.Run(variant, func(t *testing.T) {
			mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
			shipLagSeq(t, mainDir, false, "pr-branch", head)
			if variant == "plain" {
				t.Setenv("GH_HINT", "")
			}
			if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
				t.Fatalf("%d %s", code, out)
			}
			if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["pr_head"] != head {
				t.Errorf("%v", m)
			}
		})
	}
}

// wantNamed: the refusal names the gh command and the start of what it printed.
func wantNamed(t *testing.T, out, cmd, answer string) {
	t.Helper()
	if !strings.Contains(out, cmd) || !strings.Contains(out, answer) {
		t.Errorf("want %q and %q named:\n%s", cmd, answer, out)
	}
}

func TestDoneUnreadableGhAnswerIsNamed(t *testing.T) {
	r := newDoneRig(t)
	r.shipped(7)
	t.Setenv("FAKE_GH_NOJSON", "1")
	code, out := horde(t, "done", r.task)
	if code == 0 || !r.hasBranch() {
		t.Errorf("%d branch %v\n%s", code, r.hasBranch(), out)
	}
	wantNamed(t, out, "gh pr view 7 --json state", "hint: if you need to wait")
}

func TestShipUnreadablePRHeadIsNamed(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	shipLagSeq(t, mainDir, false, "pr-branch", "NOJSON")
	t.Setenv("GH_HINT", "") // the named output starts with the answer itself
	code, out := horde(t, "ship", taskDir, "7")
	if code != 3 {
		t.Errorf("%d %s", code, out)
	}
	wantNamed(t, out, "gh pr view 7 --json headRefOid,headRefName,isCrossRepository", "not json")
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Error("record written")
	}
}

func TestShipWithoutNumberUnreadablePRListIsNamed(t *testing.T) {
	r := newQueueRig(t, queueShip)
	t.Setenv("FAKE_GH_NOJSON", "pr list*")
	t.Setenv("GH_HINT", "")
	a := r.task("A", "a1.txt", "a\n")
	code, out := horde(t, "ship", a.dir)
	if code == 0 || r.ran() != 0 || r.originRef("refs/heads/task/A") != "" {
		t.Errorf("%d ran %d\n%s", code, r.ran(), out)
	}
	wantNamed(t, out, "gh pr list --head task/A", "not json")
}

func TestShipTasksUnreadablePRBaseIsNamed(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b, head, review := built(t, r)
	t.Setenv("FAKE_GH_NOJSON", "pr view 7 --json baseRefName*")
	t.Setenv("GH_HINT", "")
	code, out := shipBoth(t, a, b, head[:7], review)
	if code == 0 || r.ran() != 0 {
		t.Errorf("%d ran %d\n%s", code, r.ran(), out)
	}
	wantNamed(t, out, "gh pr view 7 --json baseRefName,isCrossRepository", "not json")
}
