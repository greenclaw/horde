package gate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/testkit"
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
	r.markRiskDelivered(t)
	if _, err := RecordReview(r.taskDir, "reviewer", testkit.ReviewFile(t, testkit.GateClean), r.headSHA, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(r)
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
	code := RunGate([]string{"--record", "docs", r.taskDir, "pass", notes, "--started", testkit.Git(t, r.worktree, "rev-parse", "HEAD")}, strings.NewReader(""), &b, &b)
	return code, b.String()
}

// A lead check pass recorded on the claimed head before the lead's docs commit did not see those docs: it does not
// carry to the tip, and the lead records it again.
func TestGatePostAcceptLeadCheckRecordedBefore(t *testing.T) {
	r, out, code := postAcceptRigWith(t, "Lead checks before ship: docs\n", func(r *minorRig) {
		if code, out := recordDocs(t, r); code != 0 {
			t.Fatalf("record: %d %s", code, out)
		}
		time.Sleep(1100 * time.Millisecond) // the docs commit lands in a later second than the record
	}, "docs/a.md")
	if code != 3 || !strings.Contains(out, "lead check docs on ") || !strings.Contains(out, "its pass record is on "+r.headSHA[:7]+", not the head") {
		t.Fatalf("%d %s", code, out)
	}
}

// A docs pass recorded on the claimed head in the exact same second as a later post-accept commit cannot prove it saw
// that commit (git commit timestamps are whole seconds), nor can a fractional timestamp in that same second.
func TestGatePostAcceptLeadCheckSameSecondBefore(t *testing.T) {
	ts := time.Now().UTC().Truncate(time.Second)
	for _, recTS := range []string{ts.Format(time.RFC3339), ts.Add(900 * time.Millisecond).Format(time.RFC3339Nano)} {
		t.Run(recTS, func(t *testing.T) {
			t.Setenv("GIT_COMMITTER_DATE", ts.Format(time.RFC3339))
			t.Setenv("GIT_AUTHOR_DATE", ts.Format(time.RFC3339))
			r, out, code := postAcceptRigWith(t, "Lead checks before ship: docs\n", func(r *minorRig) {
				notes := filepath.Join(t.TempDir(), "docs.md")
				testkit.Write(t, notes, "docs match\n")
				if err := os.MkdirAll(filepath.Join(r.taskDir, "preship"), 0o700); err != nil {
					t.Fatal(err)
				}
				testkit.Write(t, filepath.Join(r.taskDir, "preship", "docs.json"), testkit.JsonLine(t, PreshipRecord{
					Check: "docs", Result: "pass", Head: r.headSHA, Started: r.headSHA, File: notes, TS: recTS,
				}))
			}, "docs/a.md")
			if code != 3 || !strings.Contains(out, "lead check docs on ") || !strings.Contains(out, "its pass record is on "+r.headSHA[:7]+", not the head") {
				t.Fatalf("stale docs pass accepted at %s: %d %s", recTS, code, out)
			}
		})
	}
}

// A docs pass recorded on a post-accept tip sets made_on to that tip so it counts in the same second, and does not count
// for a second docs commit made on top in that same second.
func TestGatePostAcceptLeadCheckSameSecondOnTip(t *testing.T) {
	ts := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	t.Setenv("GIT_COMMITTER_DATE", ts)
	t.Setenv("GIT_AUTHOR_DATE", ts)
	r, _, _ := postAcceptRigWith(t, "Lead checks before ship: docs\n", nil, "docs/a.md")
	tip := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	if code, out := recordDocs(t, r); code != 0 || !strings.Contains(out, "gate: recorded docs pass on "+r.headSHA[:7]) {
		t.Fatalf("record: %d %s", code, out)
	}
	if got := testkit.Read(t, filepath.Join(r.taskDir, "preship", "docs.json")); !strings.Contains(got, `"made_on": "`+tip+`"`) {
		t.Fatalf("pass on tip lacks made_on %s: %s", tip, got)
	}
	var b strings.Builder
	if code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b); code != 0 || !strings.HasSuffix(b.String(), "gate: clean, ready for the lead's ship\n") {
		t.Fatalf("same-second pass on tip rejected: %d %s", code, b.String())
	}
	testkit.Write(t, filepath.Join(r.worktree, "docs", "b.md"), "b\n")
	testkit.Git(t, r.worktree, "add", "docs/b.md")
	testkit.Git(t, r.worktree, "commit", "-q", "-m", "docs: second")
	b.Reset()
	if code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b); code != 3 || !strings.Contains(b.String(), "lead check docs on ") {
		t.Fatalf("pass on first tip counted for second tip: %d %s", code, b.String())
	}
}

// A smoke pass recorded on a first post-accept tip carries over to a second docs-only tip on top.
func TestGatePostAcceptSmokePassOnTipCarriesToNextTip(t *testing.T) {
	r, _, _ := postAcceptRigWith(t, "Lead checks before ship: smoke\n", nil, "docs/a.md")
	tip1 := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	notes := filepath.Join(t.TempDir(), "smoke.md")
	testkit.Write(t, notes, "smoke ok\n")
	var b strings.Builder
	if code := RunGate([]string{"--record", "smoke", r.taskDir, "pass", notes, "--started", tip1}, strings.NewReader(""), &b, &b); code != 0 {
		t.Fatalf("record on tip1: %d %s", code, b.String())
	}
	testkit.Write(t, filepath.Join(r.worktree, "docs", "b.md"), "b\n")
	testkit.Git(t, r.worktree, "add", "docs/b.md")
	testkit.Git(t, r.worktree, "commit", "-q", "-m", "docs: second")
	b.Reset()
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b)
	if code != 0 || !strings.Contains(b.String(), "lead check smoke: carried over from "+tip1[:7]+" (later commits touch only Post-accept paths)") {
		t.Fatalf("smoke pass on tip1 did not carry to tip2: %d %s", code, b.String())
	}
}

// A docs pass recorded on the claimed head sets made_on to that head, so a later docs tip with an earlier committer
// date (clock skew or backdated commit) is still refused.
func TestGatePostAcceptDocsPassOnClaimedBackdatedTip(t *testing.T) {
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Format(time.RFC3339)
	_, out, code := postAcceptRigWith(t, "Lead checks before ship: docs\n", func(r *minorRig) {
		if code, out := recordDocs(t, r); code != 0 {
			t.Fatalf("record: %d %s", code, out)
		}
		if got := testkit.Read(t, filepath.Join(r.taskDir, "preship", "docs.json")); !strings.Contains(got, `"made_on": "`+r.headSHA+`"`) {
			t.Fatalf("pass on claimed head lacks made_on %s: %s", r.headSHA, got)
		}
		t.Setenv("GIT_COMMITTER_DATE", past)
		t.Setenv("GIT_AUTHOR_DATE", past)
	}, "docs/a.md")
	if code != 3 || !strings.Contains(out, "lead check docs on ") {
		t.Fatalf("docs pass on claimed head counted for backdated tip: %d %s", code, out)
	}
}

// A docs pass recorded on a post-accept tip must not count if that tip is dropped and the tree returns to the claimed head.
func TestGatePostAcceptDocsPassOnTipRejectedWhenTipDropped(t *testing.T) {
	r, _, _ := postAcceptRigWith(t, "Lead checks before ship: docs\n", nil, "docs/a.md")
	if code, out := recordDocs(t, r); code != 0 {
		t.Fatalf("record on tip: %d %s", code, out)
	}
	testkit.Git(t, r.worktree, "reset", "-q", "--hard", r.headSHA)
	var b strings.Builder
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b)
	if code != 3 || !strings.Contains(b.String(), "lead check docs on "+r.headSHA[:7]) {
		t.Fatalf("docs pass from dropped tip accepted on claimed head: %d %s", code, b.String())
	}
}

// A smoke pass begun on the claimed head and recorded on a post-accept tip keeps made_on=claimed, so LeadCheckRefusals
// still reports that the pass was made on the claimed head rather than the tip.
func TestGatePostAcceptSmokeStartedOnClaimedKeepsMadeOn(t *testing.T) {
	r, _, _ := postAcceptRigWith(t, "Lead checks before ship: smoke\n", nil, "docs/a.md")
	tip := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	notes := filepath.Join(t.TempDir(), "smoke.md")
	testkit.Write(t, notes, "smoke ok\n")
	var b strings.Builder
	if code := RunGate([]string{"--record", "smoke", r.taskDir, "pass", notes, "--started", r.headSHA}, strings.NewReader(""), &b, &b); code != 0 {
		t.Fatalf("record: %d %s", code, b.String())
	}
	if got := testkit.Read(t, filepath.Join(r.taskDir, "preship", "smoke.json")); !strings.Contains(got, `"made_on": "`+r.headSHA+`"`) {
		t.Fatalf("expected made_on=%s, got: %s", r.headSHA, got)
	}
	whys, notesOut := LeadCheckRefusals(r.taskDir, r.worktree, r.headSHA, tip, false, []string{"docs/**"})
	if len(whys) != 0 {
		t.Fatalf("unexpected refusals: %q", whys)
	}
	want := "made on " + r.headSHA[:7] + ", not on the head " + tip[:7] + " (" + postAcceptWhy + ")"
	if len(notesOut) != 1 || !strings.Contains(notesOut[0], want) {
		t.Fatalf("notes=%q, want substring %q", notesOut, want)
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

func recordDocsAs(t *testing.T, r *minorRig, result string) {
	t.Helper()
	notes := filepath.Join(t.TempDir(), "docs.md")
	testkit.Write(t, notes, "docs stale\n")
	var b strings.Builder
	if code := RunGate([]string{"--record", "docs", r.taskDir, result, notes, "--started", testkit.Git(t, r.worktree, "rev-parse", "HEAD")}, strings.NewReader(""), &b, &b); code != 0 {
		t.Fatalf("record: %d %s", code, b.String())
	}
}

// A fail recorded on the claimed head does not carry to the tip: the lead's docs commit may be its answer, and the
// same notes must not go to the executor as a fix round.
func TestGatePostAcceptLeadCheckFailNotCarried(t *testing.T) {
	r, out, code := postAcceptRigWith(t, "Lead checks before ship: docs\n", func(r *minorRig) { recordDocsAs(t, r, "fail") }, "docs/a.md")
	if code != 3 || !strings.Contains(out, "lead check docs on ") || !strings.Contains(out, "its fail record is on "+r.headSHA[:7]+", not the head") {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-1.md")); err == nil {
		t.Fatal("a fix round was written")
	}
}

// A round delivered on the claimed head that the executor answered without a commit is still the lead's after the
// lead's docs commit moved the tree: the same findings must not go out again.
func TestGatePostAcceptReclaimWithoutCommit(t *testing.T) {
	const findings = "- F1 | minor | b.txt:1 | stale\nVerdict: fix first\nVerified: the diff"
	_, out, code := postAcceptRigWith(t, "", func(r *minorRig) {
		// the claimed head's review has findings, so it is not carried and a reviewer (a fake claude) runs on the tip
		if _, err := RecordReview(r.taskDir, "reviewer", testkit.ReviewFile(t, findings), r.headSHA, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
		testkit.Executable(t, filepath.Join(r.bin, "claude"), `#!/bin/sh
cat > /dev/null
d="$CLAUDE_CONFIG_DIR/projects/$(pwd -P | tr -c 'A-Za-z0-9\n' -)"
mkdir -p "$d"
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git diff %s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"diff --git a/docs/a.md b/docs/a.md"}]}}\n' "$BASE..$(git rev-parse HEAD)" > "$d/run.jsonl"
cat "$FAKE/answer"
`)
		testkit.Write(t, filepath.Join(r.fake, "answer"), testkit.JsonLine(t, answerJSON(findings, "run")))
		t.Setenv("FAKE", r.fake)
		t.Setenv("BASE", r.headSHA) // after a round only the change since the last review is reviewed
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		t.Setenv("PATH", r.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		round := filepath.Join(r.taskDir, "fix-round-1.md")
		testkit.Write(t, round, "- [review] F1 b.txt:1: stale\n")
		sends := filepath.Join(r.taskDir, "sends.jsonl")
		testkit.Write(t, sends, testkit.Read(t, sends)+testkit.JsonLine(t, executor.SendRow{
			At: time.Now().Add(-5 * time.Second).UTC().Format(time.RFC3339), Kind: "message", File: round, Head: r.headSHA, Result: "landed",
		}))
	}, "docs/a.md")
	if code != 3 || !strings.Contains(out, "gate: lead decides (the executor claimed again without a commit after fix-round-1.md; read its answers)") {
		t.Fatalf("%d %s", code, out)
	}
}

// An unreadable profile still lets the brief's refusals come first, as before the tree step read it.
func TestGatePostAcceptProfileReadOrder(t *testing.T) {
	r := newMinorRig(t, "lead (fresh reviewer)")
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(profile, 0o755); err != nil { // reading it fails, and not with ErrNotExist
		t.Fatal(err)
	}
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA+"\n", "", 1))
	var b strings.Builder
	if code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b); code != 1 || !strings.Contains(b.String(), "the brief names no \"Base: <branch> @ <commit>\"") {
		t.Fatalf("%d %s", code, b.String())
	}
}

// A fail the lead records on the post-accept tip is the tip's and goes out as a fix round with the lead's notes.
func TestGatePostAcceptLeadCheckFailRecordedAfter(t *testing.T) {
	r, _, _ := postAcceptRigWith(t, "Lead checks before ship: docs\n", nil, "docs/a.md")
	recordDocsAs(t, r, "fail")
	tip := testkit.Git(t, r.worktree, "rev-parse", "HEAD")
	if rec := testkit.Read(t, filepath.Join(r.taskDir, "preship", "docs.json")); !strings.Contains(rec, `"head": "`+tip+`"`) {
		t.Fatalf("the fail is not on the tip: %s", rec)
	}
	var b strings.Builder
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b)
	round, err := os.ReadFile(filepath.Join(r.taskDir, "fix-round-1.md"))
	if err != nil || !strings.Contains(string(round), "- [docs] docs stale") {
		t.Fatalf("%d %s\nround: %s %v", code, b.String(), round, err)
	}
}

// A moved tree with an unreadable profile names the profile error, not a new claim that would not help.
func TestGatePostAcceptUnreadableProfile(t *testing.T) {
	r, _, _ := postAcceptRig(t, "docs/a.md")
	profile := filepath.Join(r.mainDir, ".horde", "profile.md")
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	// past the docs file's mtime, else acceptance names the profile error first
	writeMinorStopCheck(t, r.taskDir, r.worktree, r.headSHA, 2*time.Second)
	var b strings.Builder
	code := RunGate([]string{r.taskDir}, strings.NewReader(""), &b, &b)
	if code != 1 || !strings.Contains(b.String(), "moved from the accepted head") || !strings.Contains(b.String(), "profile.md: is a directory") || strings.Contains(b.String(), "claim completion again") {
		t.Fatalf("%d %s", code, b.String())
	}
}

// The re-claim guard is fixRound's: with no fix round to send (the lead recorded a clean review on the claimed head
// after the executor's answer), a round on the claimed head does not stop the gate.
func TestGatePostAcceptReclaimThenCleanReview(t *testing.T) {
	_, out, code := postAcceptRigWith(t, "", func(r *minorRig) {
		round := filepath.Join(r.taskDir, "fix-round-1.md")
		testkit.Write(t, round, "- [review] F1 b.txt:1: stale\n")
		sends := filepath.Join(r.taskDir, "sends.jsonl")
		testkit.Write(t, sends, testkit.Read(t, sends)+testkit.JsonLine(t, executor.SendRow{
			At: time.Now().Add(-5 * time.Second).UTC().Format(time.RFC3339), Kind: "message", File: round, Head: r.headSHA, Result: "landed",
		}))
		if _, err := RecordReview(r.taskDir, "reviewer", testkit.ReviewFile(t, testkit.GateClean), r.headSHA, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
	}, "docs/a.md")
	if code != 0 || !strings.HasSuffix(out, "gate: clean, ready for the lead's ship\n") {
		t.Fatalf("%d %s", code, out)
	}
}
