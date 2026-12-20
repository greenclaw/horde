package horde

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// Issue t:#232: (1) a dev-review-gate task whose head conflicts with origin/<base> gets the merge round before the lead
// runs the workflow; (2) after the executor merges the base in, an earlier review carries over when the task-side
// patch is unchanged outside the Post-accept paths.

const baseCarryLine = "review %s: carried over from %.7s (base merge; task patch unchanged outside Post-accept paths)"

// docsProfile adds docs/** as the profile's Post-accept paths.
func (r *gateRig) docsProfile() {
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	testkit.Write(r.t, profile, testkit.Read(r.t, profile)+"Post-accept paths: docs/**\n")
}

// mergeBase merges origin/main into the executor's tree; a conflict in docs/spec.md is resolved with both sides. The
// merge is the new head.
func (r *gateRig) mergeBase() {
	r.t.Helper()
	testkit.Git(r.t, r.worktree, "fetch", "-q", "origin")
	if exec.Command("git", "-C", r.worktree, "merge", "-q", "--no-edit", "origin/main").Run() != nil {
		testkit.Write(r.t, filepath.Join(r.worktree, "docs", "spec.md"), "theirs\ndocs/spec.md\n")
		testkit.Git(r.t, r.worktree, "add", "docs/spec.md")
		testkit.Git(r.t, r.worktree, "commit", "-q", "--no-edit")
	}
	r.headSHA = testkit.Git(r.t, r.worktree, "rev-parse", "HEAD")
}

// Part 1: no dev-review-gate record on the head yet, and the head conflicts: the merge round goes out at once.
func TestGateDevReviewMissingConflictSendsMergeRound(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.origin("b.txt", "theirs\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" {
		t.Fatalf("%d %s", code, out)
	}
	r.mergeRound("1")
}

// Another kind's findings hold the merge round back: the conflict is named on the incomplete line.
func TestGateDevReviewMissingConflictKeepsFindings(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (dev-review-gate + fresh reviewer)")
	r.origin("b.txt", "theirs\n")
	r.answered()
	code, out, last := r.gate()
	if code != 2 || last != "gate: incomplete (review dev-review-gate; base check: origin/main conflicts with the head in b.txt)" {
		t.Fatalf("%d %s", code, out)
	}
	if names, _ := filepath.Glob(filepath.Join(r.taskDir, "fix-round-*.md")); len(names) != 0 {
		t.Errorf("a round was written past the reviewer's findings: %v", names)
	}
}

// The Behaviour line of the brief: a conflicting base move sends the merge round; the executor's merge, whose
// resolution changes only docs/spec.md on the task side, carries the dev-review-gate review over.
func TestGateDevReviewCarriedOverBaseMerge(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	r.docsProfile()
	r.setBrief("session", pkgDev)
	r.commitFiles("docs: spec", "docs/spec.md")
	r.claim(0)
	r.originFiles(map[string]string{"docs/spec.md": "theirs\n"})
	r.devReviewed()
	reviewed := r.headSHA
	if code, out, last := r.gate(); code != 0 || last != devMergeLine(r) {
		t.Fatalf("merge round: %d %s", code, out)
	}
	r.mergeBase()
	r.claim(3 * time.Second)
	if why := gate.ReviewGate(r.taskDir, r.headSHA, false); why != "" {
		t.Errorf("ReviewGate: %s", why)
	}
	code, out, last := r.gate()
	if code != 3 || !strings.Contains(out, fmt.Sprintf(baseCarryLine, "dev-review-gate", reviewed)) || !strings.HasPrefix(last, devLead) || strings.Contains(last, "base check") {
		t.Fatalf("%d %s", code, out)
	}
}

// A clean base merge with no task-side change carries the dev-review-gate review too.
func TestGateDevReviewCarriedOverCleanBaseMerge(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.originFiles(map[string]string{"x.go": "x\n"})
	r.devReviewed()
	reviewed := r.headSHA
	r.mergeBase()
	r.claim(3 * time.Second)
	code, out, last := r.gate()
	if code != 3 || !strings.Contains(out, fmt.Sprintf(baseCarryLine, "dev-review-gate", reviewed)) || !strings.HasPrefix(last, devLead) {
		t.Fatalf("%d %s", code, out)
	}
}

// baseCarried runs the gate on the claimed head and says whether both reviewer kinds were carried over the base merge
// from reviewed without a run, ReviewGate agreeing.
func (r *gateRig) baseCarried(reviewed string) (bool, string) {
	r.t.Helper()
	r.claim(3 * time.Second)
	shipWhy := gate.ReviewGate(r.taskDir, r.headSHA, false)
	code, out, _ := r.gate()
	lines := 0
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if strings.Contains(out, fmt.Sprintf(baseCarryLine, kind, reviewed)) {
			lines++
		}
	}
	ran := len(r.runs()) > 0
	switch {
	case lines == 2 && !ran && shipWhy == "" && code == 0:
		return true, out
	case lines == 0 && ran && strings.Contains(shipWhy, "no review recorded on the accepted head "+r.headSHA):
		return false, out
	}
	r.t.Fatalf("mixed outcome: %d carried line(s), reviewer ran %v, ReviewGate %q, gate %d:\n%s", lines, ran, shipWhy, code, out)
	return false, out
}

// baseCarryRig is carryRig with docs/** as Post-accept paths and an origin whose main adds x.go, merged into the head.
func baseCarryRig(t *testing.T) (*gateRig, string) {
	t.Helper()
	gitIdentity(t)
	r, reviewed := carryRig(t, "Post-accept paths: docs/**", testkit.GateClean)
	r.originFiles(map[string]string{"x.go": "x\n"})
	r.mergeBase()
	return r, reviewed
}

func TestReviewCarriedOverCleanBaseMerge(t *testing.T) {
	r, reviewed := baseCarryRig(t)
	if ok, out := r.baseCarried(reviewed); !ok {
		t.Fatalf("a clean base merge was not carried over:\n%s", out)
	}
}

func TestReviewCarriedOverBaseMergeDocsChange(t *testing.T) {
	r, reviewed := baseCarryRig(t)
	r.commitFiles("docs: a", "docs/a.md")
	if ok, out := r.baseCarried(reviewed); !ok {
		t.Fatalf("a base merge plus a docs change was not carried over:\n%s", out)
	}
}

func TestReviewNotCarriedOverBaseMergeCodeChange(t *testing.T) {
	r, reviewed := baseCarryRig(t)
	r.commitFiles("feat: c", "c.go")
	if ok, out := r.baseCarried(reviewed); ok {
		t.Fatalf("a base merge plus a code change was carried over:\n%s", out)
	}
}

// A git failure in the comparison (here origin cannot be fetched) carries nothing and warns once per review head.
func TestReviewNotCarriedOverBaseMergeGitError(t *testing.T) {
	r, _ := baseCarryRig(t)
	testkit.Git(t, r.mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	r.claim(3 * time.Second)
	if why := gate.ReviewGate(r.taskDir, r.headSHA, false); !strings.Contains(why, "no review recorded on the accepted head "+r.headSHA+" (the carry over the base merge could not be checked: ") {
		t.Errorf("ReviewGate does not name the git failure: %s", why)
	}
	code, out, _ := r.gate()
	if strings.Contains(out, "carried over") || len(r.runs()) == 0 || strings.Count(out, "warning: review carry over the base merge from "+r.reviews()["reviewer"][0][:7]) != 1 {
		t.Fatalf("%d %s", code, out)
	}
}

// A head that already has its reviews never runs the carry check: no fetch, no warning (reviewer F3 of e1e6639).
func TestGateNoCarryCheckWithReviewOnHead(t *testing.T) {
	r, _ := baseCarryRig(t)
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if _, err := gate.RecordReview(r.taskDir, kind, testkit.ReviewFile(t, testkit.GateClean), r.headSHA, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Git(t, r.mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	r.claim(3 * time.Second)
	code, out, _ := r.gate()
	if strings.Contains(out, "warning: review carry") || strings.Contains(out, "carried over") || len(r.runs()) != 0 {
		t.Fatalf("%d %s", code, out)
	}
}

// Risk item: another kind failed too: no merge round, but the conflict is on the incomplete line.
func TestGateDevReviewMissingConflictOtherKindFailed(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", "lead (dev-review-gate + fresh reviewer)")
	r.origin("b.txt", "theirs\n")
	r.answered()
	testkit.Write(t, filepath.Join(r.fake, "fail-reviewer"), "")
	code, out, last := r.gate()
	if code != 2 || !strings.HasPrefix(last, "gate: incomplete (") || !strings.Contains(last, "review dev-review-gate") || !strings.Contains(last, "review reviewer") ||
		!strings.HasSuffix(last, "; base check: origin/main conflicts with the head in b.txt)") {
		t.Fatalf("%d %s", code, out)
	}
	if names, _ := filepath.Glob(filepath.Join(r.taskDir, "fix-round-*.md")); len(names) != 0 {
		t.Errorf("a round was written past a failed reviewer: %v", names)
	}
}

// Risk item: a dev-review-gate record with findings carried over the merge is never clean and its findings are not
// sent by the gate: the lead gets the task.
func TestGateDevReviewWithFindingsCarriedGoesToLead(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.originFiles(map[string]string{"x.go": "x\n"})
	r.answered()
	r.leadReview("dev-review-gate", gateReviewAnswer)
	reviewed := r.headSHA
	r.mergeBase()
	r.claim(3 * time.Second)
	code, out, last := r.gate()
	names, _ := filepath.Glob(filepath.Join(r.taskDir, "fix-round-*.md"))
	if code != 3 || !strings.Contains(out, fmt.Sprintf(baseCarryLine, "dev-review-gate", reviewed)) || !strings.HasPrefix(last, devLead) ||
		strings.Contains(out, "gate: clean") || len(names) != 0 {
		t.Fatalf("%d %s (rounds %v)", code, out, names)
	}
}

// Risk items: a Base written as origin/main, and a Base branch gone from origin (a stacked task, its merge proven),
// carry in the gate and in horde ship's ReviewGate alike.
func TestReviewCarriedOverBaseMergeOtherBaseForms(t *testing.T) {
	for name, base := range map[string]string{"origin/ prefix": "origin/main", "gone from origin": "stack"} {
		t.Run(name, func(t *testing.T) {
			r, reviewed := baseCarryRig(t)
			brief := filepath.Join(r.taskDir, "brief.md")
			testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @", "Base: "+base+" @", 1))
			if base == "stack" {
				if ok, out := r.baseCarried(reviewed); !ok {
					t.Fatalf("not carried over:\n%s", out)
				}
				return
			}
			// the base check itself fetches refs/heads/origin/main and fails on this form (as before t:#232): only
			// the carry is checked here
			r.claim(3 * time.Second)
			if why := gate.ReviewGate(r.taskDir, r.headSHA, false); why != "" {
				t.Errorf("ReviewGate: %s", why)
			}
			_, out, _ := r.gate()
			if !strings.Contains(out, fmt.Sprintf(baseCarryLine, "reviewer", reviewed)) || len(r.runs()) > 0 {
				t.Fatalf("not carried over:\n%s", out)
			}
		})
	}
}
