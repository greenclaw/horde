package gate

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/executor"
	"github.com/greenclaw/horde/internal/testkit"
)

// proseRig is a gate run in the review phase with a fake claude that answers answers in turn, one per run, and keeps
// each prompt as prompt-<n> in fake.
func proseRig(t *testing.T, mode string, answers ...string) (g *gateRun, out *strings.Builder, fake string) {
	t.Helper()
	main, wt := testkit.Repo(t)
	base := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(wt, "b.txt"), "b\n")
	testkit.Git(t, wt, "add", "b.txt")
	testkit.Git(t, wt, "commit", "-q", "-m", "b")
	head := testkit.Git(t, wt, "rev-parse", "HEAD")
	dir := filepath.Join(main, ".horde", "tasks", "T-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "report.json"), "{}")
	testkit.Write(t, filepath.Join(dir, "brief.md"), "# Task T-1: test\n") // the reviewer reads its unverified decisions
	fake, bin := t.TempDir(), t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "claude"), `#!/bin/sh
n=$(( $(cat "$FAKE/n" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE/n"
cat > "$FAKE/prompt-$n"
echo "$*" > "$FAKE/args-$n"
d="$CLAUDE_CONFIG_DIR/projects/$(pwd -P | tr -c 'A-Za-z0-9\n' -)"
mkdir -p "$d"
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git diff %s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"diff --git a/b.txt b/b.txt"}]}}\n' "$RANGE" > "$d/run-$n.jsonl"
cat "$FAKE/answer-$n"
`)
	for i, a := range answers {
		testkit.Write(t, filepath.Join(fake, fmt.Sprintf("answer-%d", i+1)), testkit.JsonLine(t, answerJSON(a, fmt.Sprintf("run-%d", i+1))))
	}
	t.Setenv("FAKE", fake)
	t.Setenv("RANGE", base+".."+head)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out = &strings.Builder{}
	g = &gateRun{dir: dir, tree: wt, base: base, branch: "main", head: head, mode: mode, stdout: out, stderr: out, ctx: context.Background()}
	g.allow, g.deny = toolRules(wt)
	return g, out, fake
}

// answerJSON is a run's result for answer a: a strict-format review goes into structured_output (structuredAnswer),
// anything else (a risk list) stays the free-text result.
func answerJSON(a, session string) map[string]any {
	v := map[string]any{"result": a, "subtype": "success", "session_id": session}
	if s, ok := structuredAnswer(a); ok {
		v["result"], v["structured_output"] = "", s
	}
	return v
}

// structuredAnswer is the reviewer schema's object for a strict-format answer (F lines with indented continuation
// lines or "No findings.", "Verdict: ...", "Verified: ..."); ok false for any other line.
// ponytail: internal/horde/gate_test.go holds a twin; testkit is the shared home once a task may edit it.
func structuredAnswer(text string) (map[string]any, bool) {
	findings, verdict, verified := []any{}, "", ""
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "- F") && verdict == "":
			p := strings.SplitN(l, " | ", 4)
			if len(p) != 4 {
				return nil, false
			}
			file, line := p[2], 0
			if f, n, ok := strings.Cut(p[2], ":"); ok {
				if _, err := fmt.Sscan(n, &line); err != nil {
					return nil, false
				}
				file = f
			}
			findings = append(findings, map[string]any{"file": file, "line": line, "severity": p[1], "scenario": p[3]})
		case strings.HasPrefix(l, "  ") && len(findings) > 0:
			f := findings[len(findings)-1].(map[string]any)
			f["scenario"] = f["scenario"].(string) + "\n" + strings.TrimSpace(l)
		case l == "No findings." && len(findings) == 0:
		case strings.HasPrefix(l, "Verdict: ") && verdict == "":
			verdict = strings.TrimPrefix(l, "Verdict: ")
		case strings.HasPrefix(l, "Verified: ") && verdict != "":
			verified = strings.TrimPrefix(l, "Verified: ")
		default:
			return nil, false
		}
	}
	if verdict == "" {
		return nil, false
	}
	return map[string]any{"files_read": []any{}, "findings": findings, "verdict": verdict, "verified": verified}, true
}

// leadRecord records text as the lead's own report of kind on the head, as horde review does: a reviewer run answers
// through structured_output, so an off-format report on the head is a lead's (or one recorded before the change).
func leadRecord(t *testing.T, g *gateRun, kind, text string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), kind+".md")
	testkit.Write(t, src, text)
	if _, err := recordReview(g.dir, src, reviewRow{Kind: kind, Head: g.head}, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func runs(t *testing.T, fake string) int {
	t.Helper()
	n := 0
	if b, err := os.ReadFile(filepath.Join(fake, "n")); err == nil {
		fmt.Sscan(string(b), &n)
	}
	return n
}

const rerunAsk = "Your previous answer had this text before 'No findings.': "

// Issue 96, case 2: prose before "No findings." in the report on the head (the lead's, or one recorded before the
// structured answer) gets one re-run of that kind, recorded like any run.
func TestGateRerunsProseBeforeNoFindings(t *testing.T) {
	case2 := testkit.Read(t, "testdata/review-prose-case2.md")
	for name, c := range map[string]struct {
		second, last string
		code         int
	}{
		"well-formed again":          {testkit.GateClean, "gate: clean, ready for the lead's ship", 0},
		"fix first without findings": {"No findings.\nVerdict: fix first\nVerified: x", "gate: lead decides (unparsed review security: Verdict: fix first)", 3},
	} {
		t.Run(name, func(t *testing.T) {
			g, out, fake := proseRig(t, "session", c.second)
			leadRecord(t, g, "security", case2)
			code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0)
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if code != c.code || lines[len(lines)-1] != c.last {
				t.Fatalf("%d %s", code, out)
			}
			if n := runs(t, fake); n != 1 {
				t.Fatalf("%d reviewer runs, want 1:\n%s", n, out)
			}
			if !strings.Contains(testkit.Read(t, filepath.Join(fake, "prompt-1")), rerunAsk+"The change is a mechanical move, and I found nothing in it that opens a security problem.. If it describes a defect, write it as a finding in the findings list") {
				t.Error("the re-run prompt lacks the instruction with the quoted text")
			}
			rows, err := ReadReviewRows(g.dir)
			if err != nil || len(rows) != 2 || rows[0].Head != g.head || rows[1].Head != g.head || rows[0].File == rows[1].File {
				t.Errorf("rows %+v %v", rows, err)
			}
			out.Reset() // the next gate run on the same head: the re-run is recorded, so no second run
			if code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0); code != c.code || runs(t, fake) != 1 {
				t.Errorf("next run: %d, %d runs %s", code, runs(t, fake), out)
			}
		})
	}
}

// Issue 96, case 1: the preamble before the first F line of a recorded report goes with the finding; no re-run.
func TestGateForwardsPreambleBeforeFindings(t *testing.T) {
	g, out, fake := proseRig(t, "subagent")
	leadRecord(t, g, "silent-failure", testkit.Read(t, "testdata/review-prose-case1.md"))
	code := g.reviewPhase([]string{"silent-failure"}, "sonnet", nil, 0)
	if code != 3 || !strings.HasSuffix(strings.TrimSpace(out.String()), "gate: lead decides (Mode: subagent: send the findings to the executor with SendMessage yourself)") ||
		!strings.Contains(out.String(), "(0 important, 1 minor)") || runs(t, fake) != 0 {
		t.Fatalf("%d %d runs %s", code, runs(t, fake), out)
	}
}

// Lead addendum: the recorded report's prose before "No findings." is quoted back; a defect written there becomes a
// finding of the re-run, so the gate does not read clean.
func TestGateRerunTurnsProseDefectIntoFinding(t *testing.T) {
	prose := "The new lock in store.go is never released when the write fails, so the next ship hangs."
	g, out, fake := proseRig(t, "subagent", "- F1 | important | store.go:1 | "+prose+"\nVerdict: fix first\nVerified: x")
	leadRecord(t, g, "reviewer", prose+"\nNo findings.\nVerdict: ship\nVerified: x")
	code := g.reviewPhase([]string{"reviewer"}, "sonnet", nil, 0)
	if code != 3 || !strings.HasSuffix(strings.TrimSpace(out.String()), "gate: lead decides (Mode: subagent: send the findings to the executor with SendMessage yourself)") ||
		!strings.Contains(out.String(), "(1 important, 0 minor)") || runs(t, fake) != 1 {
		t.Fatalf("%d %d runs %s", code, runs(t, fake), out)
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(fake, "prompt-1")), rerunAsk+prose+". If it describes a defect, write it as a finding in the findings list; otherwise leave the findings list empty.") {
		t.Error("the re-run prompt does not quote the recorded report's text")
	}
}

// A re-run that failed leaves the recorded report as the one record on the head; the next gate run re-runs it.
func TestGateRerunAfterAFailedRerun(t *testing.T) {
	g, out, fake := proseRig(t, "session", "", testkit.GateClean)
	leadRecord(t, g, "security", testkit.Read(t, "testdata/review-prose-case2.md"))
	testkit.Write(t, filepath.Join(fake, "answer-1"), testkit.JsonLine(t, map[string]any{"result": "boom", "is_error": true, "session_id": "run-1"}))
	if code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0); code != 2 || runs(t, fake) != 1 {
		t.Fatalf("failed re-run: %d %s", code, out)
	}
	out.Reset()
	code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0)
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); code != 0 || lines[len(lines)-1] != "gate: clean, ready for the lead's ship" || runs(t, fake) != 2 {
		t.Fatalf("next run: %d, %d runs %s", code, runs(t, fake), out)
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(fake, "prompt-2")), rerunAsk) {
		t.Error("the second run is not the re-run")
	}
}

// The re-run that failed is still due on a later head with the same files; it asks as it would have on the first head.
func TestGateRerunStillDueOnTheSameTree(t *testing.T) {
	g, out, fake := proseRig(t, "session", "", testkit.GateClean)
	leadRecord(t, g, "security", testkit.Read(t, "testdata/review-prose-case2.md"))
	testkit.Write(t, filepath.Join(fake, "answer-1"), testkit.JsonLine(t, map[string]any{"result": "boom", "is_error": true, "session_id": "run-1"}))
	if code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0); code != 2 || runs(t, fake) != 1 {
		t.Fatalf("failed re-run: %d %s", code, out)
	}
	testkit.Git(t, g.tree, "commit", "-q", "--allow-empty", "-m", "no file changed")
	g.head = testkit.Git(t, g.tree, "rev-parse", "HEAD")
	t.Setenv("RANGE", g.base+".."+g.head)
	out.Reset()
	code := g.reviewPhase([]string{"security"}, "sonnet", nil, 0)
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); code != 0 || lines[len(lines)-1] != "gate: clean, ready for the lead's ship" || runs(t, fake) != 2 {
		t.Fatalf("the new head: %d, %d runs %s", code, runs(t, fake), out)
	}
	if !strings.Contains(testkit.Read(t, filepath.Join(fake, "prompt-2")), rerunAsk) {
		t.Error("the second run is not the re-run")
	}
	rows, err := ReadReviewRows(g.dir)
	if err != nil || len(rows) != 2 || rows[1].Head != g.head || rows[1].From != g.base {
		t.Errorf("rows %+v %v, want the re-run on the new head over the whole range", rows, err)
	}
}

// A fix round delivered while the reviewers run must be seen before decide acts, never sent a second time,
// never shipped over clean reviews, and never reported as a claim without a commit.
func TestReviewPhaseRereadsDeliveries(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
	}{
		{"findings", "- F1 | important | b.txt:1 | bug found\nVerdict: fix first"},
		{"clean", testkit.GateClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, out, _ := proseRig(t, "session", tc.answer)
			roundPath := filepath.Join(g.dir, "fix-round-1.md")
			testkit.Write(t, roundPath, "# Fix round 1\n- [review] F1 | important | b.txt:1 | old finding\n")
			if err := executor.AppendSendRow(g.dir, executor.SendRow{
				At: time.Now().UTC().Add(-5 * time.Second).Format(time.RFC3339), Kind: "fix-round", File: roundPath, Head: g.head, Result: "written", By: "gate",
			}); err != nil {
				t.Fatal(err)
			}
			landed := testkit.JsonLine(t, executor.SendRow{
				At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: roundPath, Head: g.head, Result: "landed",
			})
			claudePath, err := exec.LookPath("claude")
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Dir(claudePath)
			// Append the landed row while the reviewer runs, simulating a concurrent horde send.
			testkit.Executable(t, claudePath, testkit.Read(t, claudePath)+"\nprintf '%s\\n' \"$LANDED_ROW\" >> \"$SENDS_FILE\"\n")
			testkit.Executable(t, filepath.Join(bin, "agent-deck"), "#!/bin/sh\necho 'unexpected resend via agent-deck' >&2\nexit 1\n")
			t.Setenv("LANDED_ROW", landed)
			t.Setenv("SENDS_FILE", filepath.Join(g.dir, "sends.jsonl"))

			code := g.reviewPhase([]string{"reviewer"}, "sonnet", nil, 0)
			if code != 3 || !strings.Contains(out.String(), "fix-round-1.md was delivered while the reviewers ran") {
				t.Fatalf("reviewPhase acted on stale deliveries (code=%d), want exit 3 naming mid-review delivery:\n%s", code, out)
			}
			if strings.Contains(out.String(), "claimed again without a commit") {
				t.Fatalf("reviewPhase falsely reported a claim without a commit:\n%s", out)
			}
		})
	}
}

// A fix round delivered after reviewPhase's re-read (e.g. during baseCheck fetch or regenerate) must stop fixRound
// instead of sending the round a second time.
func TestFixRoundRereadsDeliveries(t *testing.T) {
	g, out, _ := proseRig(t, "session", testkit.GateClean)
	roundPath := filepath.Join(g.dir, "fix-round-1.md")
	testkit.Write(t, roundPath, "# Fix round 1\n- [merge] conflict\n")
	if err := executor.AppendSendRow(g.dir, executor.SendRow{
		At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: roundPath, Head: g.head, Result: "landed",
	}); err != nil {
		t.Fatal(err)
	}
	code := g.fixRound("- [merge] conflict\n", 1, nil, 0, mergeRound, "conflict with main")
	if code != 3 || !strings.Contains(out.String(), "fix-round-1.md was delivered while the gate ran") {
		t.Fatalf("fixRound acted on stale deliveries (code=%d), want exit 3 naming mid-gate delivery:\n%s", code, out)
	}
}

// A fix round delivered during baseCheck or regenerate must stop afterBase before preship, the Unproven-base exit, or shipByGate acts.
func TestAfterBaseStopsOnMidGateDelivery(t *testing.T) {
	g, out, _ := proseRig(t, "session", testkit.GateClean)
	mainDir := filepath.Dir(filepath.Dir(filepath.Dir(g.dir)))
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "Lead checks before ship: smoke\n")
	roundPath := filepath.Join(g.dir, "fix-round-1.md")
	testkit.Write(t, roundPath, "# Fix round 1\n- [review] F1 | important | b.txt:1 | bug\n")
	if err := executor.AppendSendRow(g.dir, executor.SendRow{
		At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: roundPath, Head: g.head, Result: "landed",
	}); err != nil {
		t.Fatal(err)
	}
	code := g.afterBase(nil, 0)
	if code != 3 || !strings.Contains(out.String(), "fix-round-1.md was delivered while the gate ran") {
		t.Fatalf("afterBase went on over mid-gate delivery (code=%d):\n%s", code, out)
	}
}

// A new unreadable row appended to sends.jsonl while reviewers run must stop the clean path instead of passing silently.
func TestReviewPhaseStopsOnNewUnreadableRow(t *testing.T) {
	g, out, _ := proseRig(t, "session", testkit.GateClean)
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Executable(t, claudePath, testkit.Read(t, claudePath)+"\nprintf 'not-json\\n' >> \"$SENDS_FILE\"\n")
	t.Setenv("SENDS_FILE", filepath.Join(g.dir, "sends.jsonl"))

	code := g.reviewPhase([]string{"reviewer"}, "sonnet", nil, 0)
	if code != 3 || !strings.Contains(out.String(), "sends.jsonl gained 1 unreadable row(s)") {
		t.Fatalf("reviewPhase ignored new unreadable row (code=%d):\n%s", code, out)
	}
}
