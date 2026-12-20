package gate

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// mergedBaseRig is proseRig after the base moved: origin's main gains c.txt, the executor merges it into its
// branch, and the main checkout's origin/main is left at the old base, as a lead's checkout that has not fetched.
// It returns the new base commit; g.head is the merge.
func mergedBaseRig(t *testing.T, mode string, answers ...string) (g *gateRun, out *strings.Builder, fake, moved string) {
	t.Helper()
	g, out, fake = proseRig(t, mode, answers...)
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	testkit.Git(t, main, "fetch", "-q", "origin")
	clone := filepath.Join(t.TempDir(), "c")
	testkit.Git(t, main, "clone", "-q", "-b", "main", bare, clone)
	testkit.Write(t, filepath.Join(clone, "c.txt"), "c\n")
	testkit.Git(t, clone, "add", "c.txt")
	testkit.Git(t, clone, "commit", "-q", "-m", "base moved")
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:main")
	testkit.Git(t, main, "fetch", "-q", "origin")
	testkit.Git(t, g.tree, "merge", "-q", "--no-edit", "origin/main")
	moved = testkit.Git(t, main, "rev-parse", "refs/remotes/origin/main")
	testkit.Git(t, main, "update-ref", "refs/remotes/origin/main", g.base) // the lead's stale ref
	g.head = testkit.Git(t, g.tree, "rev-parse", "HEAD")
	t.Setenv("RANGE", moved+".."+g.head) // the fake reviewer reads the task's range
	return g, out, fake, moved
}

// Feedback 2026-12-10: the executor merged a newer base into its branch; the changed files, the dev-review-gate call,
// the risk agent's and the reviewers' ranges start at the merge-base with a fresh origin/main, so the base's own c.txt
// is in none of them.
func TestTaskRangeSkipsAMergedBase(t *testing.T) {
	g, out, fake, moved := mergedBaseRig(t, "subagent", "a.go: x", testkit.GateClean)
	if files, err := g.changedFiles(); err != nil || files != "b.txt" {
		t.Errorf("changed files %q, %v; want b.txt only", files, err)
	}
	if call := g.devReviewCall(); !strings.Contains(call, `"files":["b.txt"]`) {
		t.Errorf("the dev-review-gate call names other files:\n%s", call)
	}
	want := "git diff " + moved + ".." + g.head
	if code := g.riskPhase(); code != 2 {
		t.Fatalf("risk phase %d:\n%s", code, out)
	}
	if p := testkit.Read(t, filepath.Join(fake, "prompt-1")); !strings.Contains(p, want) || strings.Contains(p, "c.txt") {
		t.Errorf("the risk prompt lacks %q or names c.txt:\n%s", want, p)
	}
	if _, _, err := g.review("reviewer", "sonnet", nil, nil, ""); err != nil {
		t.Fatalf("review: %v\n%s", err, out)
	}
	if p := testkit.Read(t, filepath.Join(fake, "prompt-2")); !strings.Contains(p, want) {
		t.Errorf("the review prompt lacks %q:\n%s", want, p)
	}
	if strings.Contains(out.String(), "warning:") {
		t.Errorf("a fetched base printed a warning:\n%s", out)
	}
}

// A failed fetch falls back to the merge-base with the local base branch and says so; the gate goes on.
func TestTaskRangeFetchFailureFallsBack(t *testing.T) {
	g, out, _, _ := mergedBaseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	testkit.Git(t, main, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	testkit.Git(t, main, "update-ref", "refs/heads/main", testkit.Git(t, main, "rev-parse", "HEAD")) // local main: the old base
	if _, err := g.changedFiles(); err != nil {
		t.Fatal(err)
	}
	local := testkit.Git(t, g.tree, "merge-base", g.head, "refs/heads/main")
	if !strings.Contains(out.String(), "warning: git fetch origin main failed") || !strings.Contains(out.String(), "the task's range starts at "+local[:7]+", from the local main") {
		t.Errorf("no warning naming the fallback:\n%s", out)
	}
	if strings.Count(out.String(), "warning:") != 1 {
		t.Errorf("want one warning line:\n%s", out)
	}
	g.devReviewCall()
	if strings.Count(out.String(), "warning:") != 1 {
		t.Errorf("the range was computed twice:\n%s", out)
	}
}

// Without an origin remote and without a base branch ref, the brief's Base commit is the start, with a warning.
func TestTaskRangeNoBranchUsesBriefBase(t *testing.T) {
	g, out, _ := proseRig(t, "session")
	g.branch = "nosuch"
	if files, err := g.changedFiles(); err != nil || files != "b.txt" {
		t.Errorf("changed files %q, %v", files, err)
	}
	if !strings.Contains(out.String(), "warning: no origin remote") || !strings.Contains(out.String(), "the brief's Base "+g.base[:7]) {
		t.Errorf("no warning naming the brief's Base:\n%s", out)
	}
}

// A fetch that outlives rangeFetchTimeout falls back, and the warning names that limit, not gitIn's longer one.
func TestTaskRangeFetchTimeout(t *testing.T) {
	g, out, _, _ := mergedBaseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	testkit.Git(t, main, "remote", "set-url", "origin", "ext::sleep 2")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "protocol.ext.allow")
	t.Setenv("GIT_CONFIG_VALUE_0", "always")
	defer func(d time.Duration) { rangeFetchTimeout = d }(rangeFetchTimeout)
	rangeFetchTimeout = 300 * time.Millisecond
	g.rangeStart()
	if !strings.Contains(out.String(), "warning: git fetch origin main timed out after 300ms; the task's range starts at ") {
		t.Errorf("no timeout warning:\n%s", out)
	}
}

// Base commits not yet on origin: the brief's Base is newer than the merge-base with origin/main, so it is the start.
func TestTaskRangeBaseAheadOfOrigin(t *testing.T) {
	g, out, _ := proseRig(t, "session")
	main := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, main, "clone", "-q", "--bare", main, bare)
	testkit.Git(t, main, "remote", "add", "origin", bare)
	testkit.Write(t, filepath.Join(main, "d.txt"), "d\n") // a local base commit, never pushed
	testkit.Git(t, main, "add", "d.txt")
	testkit.Git(t, main, "commit", "-q", "-m", "local base")
	testkit.Git(t, g.tree, "merge", "-q", "--no-edit", "main")
	g.base = testkit.Git(t, main, "rev-parse", "HEAD")
	g.head = testkit.Git(t, g.tree, "rev-parse", "HEAD")
	if files, err := g.changedFiles(); err != nil || files != "b.txt" {
		t.Errorf("changed files %q, %v; want b.txt only\n%s", files, err, out)
	}
	if strings.Contains(out.String(), "warning:") {
		t.Errorf("warning:\n%s", out)
	}
}

// An interrupted fetch prints no fallback warning.
func TestTaskRangeInterrupted(t *testing.T) {
	g, out, _, _ := mergedBaseRig(t, "session")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g.ctx = ctx
	if got := g.rangeStart(); got != g.base || out.String() != "" {
		t.Errorf("start %q, output %q", got, out)
	}
}
