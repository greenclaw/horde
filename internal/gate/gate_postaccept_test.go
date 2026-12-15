package gate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
)

// Issue #224: a lead's horde commit of Post-accept paths on the accepted head moves the executor's tree; the gate goes
// on on that tip (reviews carried over) instead of asking the executor to claim again.

// postAcceptRig is an accepted task past the risk phase, with a clean reviewer review recorded on the claimed head and
// docs/** as the profile's Post-accept paths; files are committed in the executor's tree after the claim.
func postAcceptRig(t *testing.T, files ...string) (r *minorRig, out string, code int) {
	return postAcceptRigWith(t, "", nil, files...)
}

// postAcceptRigWith adds extra to the profile and runs before ahead of the commit.
func postAcceptRigWith(t *testing.T, extra string, before func(r *minorRig), files ...string) (r *minorRig, out string, code int) {
	t.Helper()
	r = newMinorRig(t, "lead (fresh reviewer)")
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	testkit.Write(t, profile, testkit.Read(t, profile)+"Post-accept paths: docs/**\n"+extra)
	if before != nil {
		before(r)
	}
	r.markRiskDelivered(t)
	if _, err := RecordReview(r.taskDir, "reviewer", testkit.ReviewFile(t, testkit.GateClean), r.headSHA, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(r.worktree, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(r.worktree, f), f+"\n")
		testkit.Git(t, r.worktree, "add", f)
	}
	testkit.Git(t, r.worktree, "commit", "-q", "-m", "docs: after acceptance")
	if slices.ContainsFunc(files, func(f string) bool { return !strings.HasPrefix(f, "docs/") }) {
		writeMinorStopCheck(t, r.taskDir, r.worktree, r.headSHA, 2*time.Second) // past the code file's mtime: the tree step decides
	}
	var b strings.Builder
	code = RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b)
	return r, b.String(), code
}

func TestGatePostAcceptCommitGoesOn(t *testing.T) {
	r, out, code := postAcceptRig(t, "docs/a.md")
	tip := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	if code != 0 || !strings.HasSuffix(out, "gate: clean, ready for the lead's ship\n") ||
		!strings.Contains(out, "gate: phase review, head "+tip[:7]) ||
		!strings.Contains(out, "review reviewer: carried over from "+r.headSHA[:7]+" (later commits touch only Post-accept paths)") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestGatePostAcceptCodeCommitRefused(t *testing.T) {
	r, out, code := postAcceptRig(t, "docs/a.md", "c.go")
	tip := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	want := "horde: gate: the tree " + r.worktree + " moved from the accepted head " + r.headSHA[:7] + " to " + tip[:7] + "; the executor must claim completion again\n"
	if code != 1 || !strings.HasSuffix(out, want) {
		t.Fatalf("%d %s", code, out)
	}
}

// recordDocs runs horde gate --record docs pass on the task and returns its exit code and output.
func recordDocs(t *testing.T, r *minorRig) (int, string) {
	t.Helper()
	notes := filepath.Join(t.TempDir(), "docs.md")
	testkit.Write(t, notes, "docs match\n")
	var b strings.Builder
	code := RunGate([]string{"--record", "docs", r.taskDir, "pass", notes}, strings.NewReader(""), &b, &b)
	return code, b.String()
}

// A lead check recorded on the claimed head before the lead's docs commit still counts on the tip.
func TestGatePostAcceptLeadCheckRecordedBefore(t *testing.T) {
	_, out, code := postAcceptRigWith(t, "Lead checks before ship: docs\n", func(r *minorRig) {
		if code, out := recordDocs(t, r); code != 0 {
			t.Fatalf("record: %d %s", code, out)
		}
	}, "docs/a.md")
	if code != 0 || !strings.HasSuffix(out, "gate: clean, ready for the lead's ship\n") {
		t.Fatalf("%d %s", code, out)
	}
}

// After the lead's docs commit, horde gate --record still records on the claimed head, and the gate takes it.
func TestGatePostAcceptLeadCheckRecordedAfter(t *testing.T) {
	r, out, code := postAcceptRigWith(t, "Lead checks before ship: docs\n", nil, "docs/a.md")
	if code != 3 || !strings.Contains(out, "gate: lead decides (lead check docs on ") {
		t.Fatalf("no record: %d %s", code, out)
	}
	if code, out := recordDocs(t, r); code != 0 || !strings.Contains(out, "gate: recorded docs pass on "+r.headSHA[:7]) {
		t.Fatalf("record: %d %s", code, out)
	}
	var b strings.Builder
	if code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b); code != 0 || !strings.HasSuffix(b.String(), "gate: clean, ready for the lead's ship\n") {
		t.Fatalf("%d %s", code, b.String())
	}
}
