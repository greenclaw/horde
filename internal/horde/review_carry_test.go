package horde

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// A review recorded on R counts for a later head H when every commit of R..H is a non-merge commit touching only the
// profile's Post-accept paths (feedback 2026-12-11: a lead's docs commit after the review asked for a new review run).

const carryLine = "review %s: carried over from %.7s (later commits touch only Post-accept paths)"

// carryRig is a gate rig past the risk phase whose profile has postAccept as its Post-accept paths line ("" for none),
// with every package review of the brief recorded on the head R, whose text is review.
func carryRig(t *testing.T, postAccept, review string) (r *gateRig, reviewed string) {
	t.Helper()
	r = newGateRig(t, testkit.GateClean)
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	testkit.Write(t, profile, testkit.Read(t, profile)+postAccept+"\n")
	r.answered()
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if _, err := gate.RecordReview(r.taskDir, kind, testkit.ReviewFile(t, review), r.headSHA, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
	}
	return r, r.headSHA
}

// commitFiles commits every name (content: the name) in one commit of the executor's tree and returns the new head.
func (r *gateRig) commitFiles(msg string, names ...string) string {
	r.t.Helper()
	for _, n := range names {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(r.worktree, n)), 0o755); err != nil {
			r.t.Fatal(err)
		}
		testkit.Write(r.t, filepath.Join(r.worktree, n), n+"\n")
		testkit.Git(r.t, r.worktree, "add", n)
	}
	testkit.Git(r.t, r.worktree, "commit", "-m", msg)
	r.headSHA = testkit.Git(r.t, r.worktree, "rev-parse", "HEAD")
	return r.headSHA
}

// carried runs the gate on the claimed head and says whether both kinds were carried over from reviewed without a
// reviewer run; it also checks that ReviewGate agrees.
func (r *gateRig) carried(reviewed string) bool {
	r.t.Helper()
	r.claim(3 * time.Second)
	shipWhy := gate.ReviewGate(r.taskDir, r.headSHA, false) // before the gate records a review on the head
	code, out, last := r.gate()
	lines := 0
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if strings.Contains(out, fmt.Sprintf(carryLine, kind, reviewed)) {
			lines++
		}
	}
	ran := len(r.runs()) > 0
	switch {
	case lines == 2 && !ran && shipWhy == "" && code == 0 && !strings.HasPrefix(last, "gate: incomplete"):
		return true
	case lines == 0 && ran && strings.Contains(shipWhy, "no review recorded on the accepted head "+r.headSHA):
		return false
	}
	r.t.Fatalf("mixed outcome: %d carried line(s), reviewer ran %v, ReviewGate %q, gate %d:\n%s", lines, ran, shipWhy, code, out)
	return false
}

func TestReviewCarriedOverDocsOnlyCommit(t *testing.T) {
	r, reviewed := carryRig(t, "Post-accept paths: docs/**", testkit.GateClean)
	r.commitFiles("docs: a", "docs/a.md")
	r.commitFiles("docs: b", "docs/b.md")
	if !r.carried(reviewed) {
		t.Fatal("a docs-only delta was not carried over")
	}
}

func TestReviewNotCarriedOverCodeCommit(t *testing.T) {
	r, reviewed := carryRig(t, "Post-accept paths: docs/**", testkit.GateClean)
	r.commitFiles("docs: a", "docs/a.md")
	r.commitFiles("feat: c", "docs/c.md", "c.go")
	if r.carried(reviewed) {
		t.Fatal("a code commit was carried over")
	}
}

func TestReviewNotCarriedOverCodeCommitThenRevert(t *testing.T) {
	r, reviewed := carryRig(t, "Post-accept paths: docs/**", testkit.GateClean)
	r.commitFiles("feat: c", "c.go")
	testkit.Git(t, r.worktree, "rm", "-q", "c.go")
	testkit.Git(t, r.worktree, "commit", "-m", "revert c")
	r.headSHA = testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	if r.carried(reviewed) {
		t.Fatal("an executor commit touching code was carried over because a later one undid it")
	}
}

func TestReviewNotCarriedOverMergeCommit(t *testing.T) {
	r, reviewed := carryRig(t, "Post-accept paths: docs/**", testkit.GateClean)
	branch := testkit.Git(t, r.worktree, "branch", "--show-current")
	testkit.Git(t, r.worktree, "checkout", "-q", "-b", "side")
	r.commitFiles("docs: side", "docs/side.md")
	testkit.Git(t, r.worktree, "checkout", "-q", branch)
	r.commitFiles("docs: a", "docs/a.md")
	testkit.Git(t, r.worktree, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	r.headSHA = testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	if r.carried(reviewed) {
		t.Fatal("a merge commit was carried over")
	}
}

func TestReviewNotCarriedOverWithoutPostAcceptPaths(t *testing.T) {
	r, reviewed := carryRig(t, "Post-accept paths: none", testkit.GateClean)
	r.commitFiles("docs: a", "docs/a.md")
	if r.carried(reviewed) {
		t.Fatal("carried over without Post-accept paths")
	}
}

// A review with findings is not carried by the gate: the docs commit may be the answer to them, and the same findings
// would go out again. ReviewGate only needs a record, so it still counts the earlier one.
func TestGateDoesNotCarryReviewWithFindings(t *testing.T) {
	r, _ := carryRig(t, "Post-accept paths: docs/**", "- F1 | minor | docs/a.md:1 | stale -> fresh\nVerdict: fix first\nVerified: the diff")
	r.commitFiles("docs: a", "docs/a.md")
	r.claim(3 * time.Second)
	if why := gate.ReviewGate(r.taskDir, r.headSHA, false); why != "" {
		t.Errorf("ReviewGate: %s", why)
	}
	code, out, _ := r.gate()
	if strings.Contains(out, "carried over") || len(r.runs()) == 0 {
		t.Fatalf("%d %s", code, out)
	}
}
