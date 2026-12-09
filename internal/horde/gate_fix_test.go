package horde

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"horde/internal/executor"
	"horde/internal/testkit"
)

// The decision step of horde gate: parsing the reports, the fix rounds and the hand-over to the lead.

func TestGateDevReviewGateIsIncompleteUntilRecorded(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", pkgDev)
	r.answered()
	code, out, last := r.gate()
	if code != 2 || last != "gate: incomplete (review dev-review-gate)" || !strings.Contains(out, "run dev-review-gate yourself and record it with horde review") || len(r.runs()) != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := horde(t, "review", r.taskDir, "dev-review-gate", reviewFile(t, "Verdict: ship\nno findings")); code != 0 {
		t.Fatal(out)
	}
	if code, out, last = r.gate(); code != 3 || last != "gate: lead decides (the brief names dev-review-gate: its findings go back through you)" || len(r.sends()) != 1 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestGateVerdict(t *testing.T) {
	for answer, want := range map[string]string{
		"no findings\nVerdict: ship":               "Verdict: ship",
		"x:1, a\n**Verdict:** fix first":           "Verdict: fix first",
		"Verdict: fix first\nagain\nVerdict: ship": "Verdict: ship",
		"Verdict: maybe":                           "",
		"the Verdict: ship line goes last":         "",
	} {
		if got := gateVerdict(answer); got != want {
			t.Errorf("%q: got %q, want %q", answer, got, want)
		}
	}
}

func TestGateSubagentDeltaUnreadableFixRound(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("subagent", "lead (fresh reviewer)")
	r.gate()
	if code, out, _ := r.gate("--risk-delivered"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	r.claim(2 * time.Second)
	if _, err := recordReview(r.taskDir, "reviewer", reviewFile(t, "Verdict: ship"), r.headSHA, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(r.taskDir, "gone.md"), filepath.Join(r.taskDir, "fix-round-1.md")); err != nil {
		t.Fatal(err)
	}
	r.commitInWorktree("c.txt", "c\n", "c")
	r.claim(3 * time.Second)
	os.Remove(filepath.Join(r.fake, "claude.log"))
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(out, "review reviewer: failed (") || !strings.Contains(out, "fix-round-1.md") || len(r.runs()) != 0 {
		t.Fatalf("%d %s %q", code, out, r.runs())
	}
}

func TestGateDeltaFromNearestEarlierReview(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	h1 := r.headSHA
	h2 := r.commitInWorktree("c.txt", "c\n", "c")
	h3 := r.commitInWorktree("d.txt", "d\n", "d")
	for _, h := range []string{h2, h1} { // file order is not ancestry order
		if _, err := recordReview(r.taskDir, "reviewer", reviewFile(t, "Verdict: ship"), h, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
	}
	r.claim(3 * time.Second)
	if code, out, _ := r.gate(); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if p := r.prompts("reviewer"); !strings.Contains(p, "git diff "+h2+".."+h3) {
		t.Errorf("delta not from the nearest review %s:\n%s", h2, p)
	}
}

// shiftSends moves the fix-round rows of sends.jsonl d later: the rig claims in the future, a real delivery follows its
// claim.
func (r *gateRig) shiftSends(d time.Duration) {
	r.t.Helper()
	var b strings.Builder
	for _, row := range r.rows() {
		at, err := time.Parse(time.RFC3339, row.At)
		if err != nil {
			r.t.Fatal(err)
		}
		if executor.FixRoundFile.MatchString(filepath.Base(row.File)) {
			row.At = at.Add(d).UTC().Format(time.RFC3339)
		}
		line, _ := json.Marshal(row)
		b.Write(append(line, '\n'))
	}
	testkit.Write(r.t, filepath.Join(r.taskDir, "sends.jsonl"), b.String())
}

func (r *gateRig) gateRounds() (n int) {
	for _, row := range r.rows() {
		if row.Kind == "fix-round" && row.By == "gate" {
			n++
		}
	}
	return n
}

func TestGateFixRoundsUntilClean(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" || strings.Contains(r.deckLogOrEmpty(), "session command") {
		t.Fatalf("round 1: %d %s", code, out)
	}
	r.shiftSends(time.Minute)
	if code, out, last := r.gate(); code != 0 || last != "gate: waiting for the fix round" || len(r.runs()) != 2 {
		t.Fatalf("waiting: %d %s", code, out)
	}

	r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(2 * time.Minute)
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 2 sent (4 findings)" || len(r.runs()) != 4 {
		t.Fatalf("round 2: %d %s", code, out)
	}
	if !strings.Contains(r.deckLog(), "session command sess-1 /model opus") || !strings.Contains(out, "switched to opus") {
		t.Errorf("round 2 to a sonnet executor did not switch it to opus:\n%s", r.deckLog())
	}
	if p := r.prompts("reviewer"); !strings.Contains(p, filepath.Join(r.taskDir, "fix-round-1.md")) {
		t.Errorf("the delta prompt does not name round 1")
	}

	r.commitInWorktree("d.txt", "d\n", "fix: d")
	r.claim(3 * time.Minute)
	code, out, last = r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides (round 3 needs the lead's decision on the labels first: write ") {
		t.Fatalf("round 3: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-3.md")); err == nil {
		t.Error("round 3 was written without the lead's decision")
	}
	testkit.Write(t, filepath.Join(r.taskDir, "decision-round-3.md"), "mostly [execution]: go on\n")
	if code, out, last = r.gate(); code != 0 || last != "gate: fix round 3 sent (4 findings)" || len(r.runs()) != 6 {
		t.Fatalf("round 3 after the decision: %d %s", code, out)
	}
	if n := strings.Count(r.deckLog(), "session command"); n != 1 {
		t.Errorf("%d model switches, want 1", n)
	}

	r.commitInWorktree("e.txt", "e\n", "fix: e")
	r.claim(4 * time.Minute)
	r.answerAs("reviewer", gateClean)
	r.answerAs("silent-failure", gateClean)
	if code, out, last = r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
		t.Fatalf("clean: %d %s", code, out)
	}
	if n := r.gateRounds(); n != 3 {
		t.Errorf("%d gate rows, want 3", n)
	}
}

func TestGateFixRoundNotDelivered(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	r.delivery(`{"state":"failed","reason":"composer gone"}`)
	code, out, last := r.gate()
	if code != 2 || !strings.Contains(out, "\ngate: incomplete (fix round: fix-round-1.md not delivered: send: failed: composer gone") || !strings.Contains(last, "composer gone") {
		t.Fatalf("%d %s", code, out)
	}
	fix := filepath.Join(r.taskDir, "fix-round-1.md")
	if _, err := os.Stat(fix); err != nil {
		t.Fatal("the undelivered round was not kept")
	}
	mine := "# Fix round 1, edited by the lead\n- [review] F1 kept\n- [fix] the lead's own finding\n"
	testkit.Write(t, fix, mine)
	r.delivery(`{"state":"landed"}`)
	if code, out, last = r.gate(); code != 0 || last != "gate: fix round 1 sent (2 findings)" || len(r.runs()) != 2 || r.gateRounds() != 1 {
		t.Fatalf("resend: %d %s %q", code, out, r.runs())
	}
	if got := testkit.Read(t, fix); got != mine || !strings.HasSuffix(testkit.Read(t, filepath.Join(r.fake, "sent.txt")), mine) {
		t.Errorf("the round was rewritten or not sent as it is: %q", got)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-2.md")); err == nil {
		t.Error("the resend wrote a new round")
	}
}

// A run that died between the gate's row and its file: the next run writes that round, with no second row.
func TestGateFixRoundRowWithoutFile(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	if err := executor.AppendSendRow(r.taskDir, executor.SendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "fix-round", File: filepath.Join(r.taskDir, "fix-round-1.md"), Head: r.headSHA, Result: "written", By: "gate"}); err != nil {
		t.Fatal(err)
	}
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" || r.gateRounds() != 1 {
		t.Fatalf("%d %s %d", code, out, r.gateRounds())
	}
}

func TestGateLeadDecides(t *testing.T) {
	freeform := testkit.Read(t, "testdata/review-freeform-fix-first.md")
	for name, tc := range map[string]struct {
		arrange func(r *gateRig)
		want    string
	}{
		"free-form report": {func(r *gateRig) { r.answerAs("reviewer", freeform) }, "unparsed review reviewer: GATE-1 silent-failure review (read-only)"},
		"no findings, fix first": {func(r *gateRig) { r.answerAs("silent-failure", "No findings.\nVerdict: fix first") },
			"unparsed review silent-failure: Verdict: fix first"},
		"a draft of the lead": {func(r *gateRig) { testkit.Write(r.t, filepath.Join(r.taskDir, "fix-round-1.md"), "- [fix] mine\n") },
			"fix-round-1.md was never delivered and horde gate did not write it: send it or remove it"},
		"subagent": {func(r *gateRig) { r.setBrief("subagent", pkgSpecS) }, "Mode: subagent: send the findings to the executor with SendMessage yourself"},
		"a finding after a clean verdict": {func(r *gateRig) {
			r.answerAs("reviewer", gateClean+"\n- F1 | important | a.go:1 | late")
			r.answerAs("silent-failure", gateClean)
		}, "unparsed review reviewer: after Verdict: ship: - F1 | important | a.go:1 | late"},
		"round delivered on an unknown head": {func(r *gateRig) {
			fix := filepath.Join(r.taskDir, "fix-round-1.md")
			testkit.Write(r.t, fix, "- [fix] mine\n")
			if err := executor.AppendSendRow(r.taskDir, executor.SendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: fix, Result: "landed"}); err != nil {
				r.t.Fatal(err)
			}
		}, "the head at the delivery of fix-round-1.md is unknown, so a commit since then is not proven; read the executor's answers"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateReviewAnswer)
			r.answered()
			tc.arrange(r)
			before := r.rows()
			code, out, last := r.gate()
			if code != 3 || last != "gate: lead decides ("+tc.want+")" {
				t.Fatalf("%d %s", code, out)
			}
			if rows := r.rows(); len(rows) != len(before) {
				t.Errorf("rows written: %+v", rows[len(before):])
			}
			if name == "subagent" || strings.HasPrefix(name, "no findings") || name == "free-form report" {
				if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-1.md")); err == nil {
					t.Error("a fix round was written")
				}
			}
		})
	}
}

func TestParseReview(t *testing.T) {
	for _, f := range []string{"testdata/review-freeform-fix-first.md", "testdata/review-freeform-ship.md"} {
		if p := parseReview(testkit.Read(t, f)); p.bad == "" {
			t.Errorf("%s parsed: %+v", f, p)
		}
	}
	for answer, want := range map[string]string{ // findings or "bad: <line>"
		"No findings.\nVerdict: ship\nVerified: x":                                              "0",
		"\nNo findings.\n\nVerdict: ship\n":                                                     "0",
		"- F1 | important | a.go:1 | x\n\n- F2 | Minor | b.go | y\nVerdict: fix first":          "2",
		"- F1 | minor | a.go | x\n  more\n\tand more\nVerdict: ship\nVerified: x\nanything":     "1",
		"No findings.\nVerdict: fix first":                                                      "bad: Verdict: fix first",
		"- F1 | important | a.go:1 | x":                                                         "bad: no Verdict line",
		"Verdict: ship":                                                                         "bad: no findings part before Verdict: ship",
		"Findings\n- F1 | important | a.go:1 | x\nVerdict: fix first":                           "bad: Findings",
		"- F1 | a.go:1 | x\nVerdict: fix first":                                                 "bad: - F1 | a.go:1 | x",
		"- F1 | high | a.go:1 | x\nVerdict: fix first":                                          "bad: - F1 | high | a.go:1 | x",
		"- F1 | important | <file>:<line> | x\nVerdict: fix first":                              "bad: - F1 | important | <file>:<line> | x",
		"  indented first\nVerdict: ship":                                                       "bad:   indented first",
		"No findings.\n- F1 | minor | a.go | x\nVerdict: ship":                                  "bad: - F1 | minor | a.go | x",
		"- F1 | minor | a.go | x\nNo findings.\nVerdict: ship":                                  "bad: No findings.",
		"- F1 | minor | a.go | x\n**Verdict:** fix first":                                       "bad: **Verdict:** fix first",
		"- F1 | minor | a.go | x\nVerdict: fix first (F1 only)":                                 "bad: Verdict: fix first (F1 only)",
		"no findings\nVerdict: ship":                                                            "bad: no findings",
		"No findings.\nVerdict: ship\nVerified: x\n- F1 | important | a.go:1 | late":            "bad: after Verdict: ship: - F1 | important | a.go:1 | late",
		"No findings.\nVerdict: ship\nVerdict: fix first":                                       "bad: after Verdict: ship: Verdict: fix first",
		"No findings.\nVerdict: ship\nVerified: x\n**Verdict:** fix first":                      "bad: after Verdict: ship: **Verdict:** fix first",
		"- F1 | minor | a.go | x\nVerdict: fix first\nVerified: y\n- F2 | important | b.go | z": "bad: after Verdict: fix first: - F2 | important | b.go | z",
		"- F1 | minor | a.go | says Verdict: ship\nVerdict: fix first\nVerified: the verdict":   "1",
		"- F1 | minor | a.go | x\n - F2 | minor | b.go | y\nVerdict: fix first":                 "bad:  - F2 | minor | b.go | y",
	} {
		p := parseReview(answer)
		got := fmt.Sprint(len(p.findings))
		if p.bad != "" {
			got = "bad: " + p.bad
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", answer, got, want)
		}
	}
	p := parseReview("- F1 | important | a.go:1 | x\n  y\n- F2 | minor | b | z\nVerdict: fix first")
	if !slices.Equal(p.findings, []string{"- F1 | important | a.go:1 | x\n  y", "- F2 | minor | b | z"}) || p.counts() != "(1 important, 1 minor)" {
		t.Errorf("%q %s", p.findings, p.counts())
	}
}

// An uncertain send may have reached the executor: the next findings take the next number, round 1 stays as sent.
func TestGateUncertainRoundKeepsItsNumber(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	r.delivery(`{"state":"uncertain","reason":"not seen yet"}`)
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(out, "gate: incomplete (fix round: fix-round-1.md not delivered: send: uncertain") {
		t.Fatalf("%d %s", code, out)
	}
	fix1 := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md"))
	// the executor never claims: the gate does not wait forever on a round that may not have arrived
	r.shiftSends(time.Minute)
	if code, out, last := r.gate(); code != 3 || last != "gate: lead decides (fix round 1 delivery unproven: look, then send it again with horde send)" || len(r.runs()) != 2 {
		t.Fatalf("never claimed: %d %s", code, out)
	}
	r.delivery(`{"state":"landed"}`)
	r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(2 * time.Minute)
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 2 sent (4 findings)" {
		t.Fatalf("%d %s", code, out)
	}
	if testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")) != fix1 {
		t.Error("round 1 was overwritten")
	}
}

func TestGateNoReviewRequired(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "none")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: no review required by the brief" || len(r.runs()) != 0 {
		t.Fatalf("%d %s %q", code, out, r.runs())
	}
}

// An undelivered round of an earlier head is not sent: its findings are stale and the current ones would go nowhere.
func TestGateUnsentRoundOfAnotherHead(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	h1 := r.headSHA
	r.delivery(`{"state":"failed","reason":"composer gone"}`)
	if code, out, _ := r.gate(); code != 2 {
		t.Fatalf("%d %s", code, out)
	}
	fix := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md"))
	r.delivery(`{"state":"landed"}`)
	h2 := r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Second)
	sent := len(r.sends())
	code, out, last := r.gate()
	if code != 3 || last != "gate: lead decides (fix round 1 was built for "+h1[:7]+", the head is now "+h2[:7]+")" || len(r.sends()) != sent {
		t.Fatalf("%d %s", code, out)
	}
	if testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")) != fix {
		t.Error("the round was rewritten")
	}
}

// gateHeads are the heads of the gate's rows, in order.
func (r *gateRig) gateHeads() (heads []string) {
	for _, row := range r.rows() {
		if row.Kind == "fix-round" && row.By == "gate" {
			heads = append(heads, row.Head[:7])
		}
	}
	return heads
}

// The lead removes a stale round: the gate writes this head's findings under the same number with a row for this
// head, and a failed send of it is resent later, not refused as stale.
func TestGateStaleRoundRemovedByTheLead(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	h1 := r.headSHA
	r.delivery(`{"state":"failed","reason":"composer gone"}`)
	r.gate()
	h2 := r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Second)
	if code, out, _ := r.gate(); code != 3 {
		t.Fatalf("stale: %d %s", code, out)
	}
	fix := filepath.Join(r.taskDir, "fix-round-1.md")
	os.Remove(fix)
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(testkit.Read(t, fix), "reviews of "+h2[:7]) {
		t.Fatalf("rewritten for h2: %d %s", code, out)
	}
	if got := r.gateHeads(); !slices.Equal(got, []string{h1[:7], h2[:7]}) {
		t.Errorf("gate rows %v", got)
	}
	r.delivery(`{"state":"landed"}`)
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" || len(r.gateHeads()) != 2 {
		t.Fatalf("resend: %d %s", code, out)
	}
}

// A run that died between its row and its file, then a new commit: the file is built for the new head and so is a new row.
func TestGateRowWithoutFileThenNewHead(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	h1 := r.headSHA
	if err := executor.AppendSendRow(r.taskDir, executor.SendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "fix-round", File: filepath.Join(r.taskDir, "fix-round-1.md"), Head: h1, Result: "written", By: "gate"}); err != nil {
		t.Fatal(err)
	}
	h2 := r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Second)
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.gateHeads(); !slices.Equal(got, []string{h1[:7], h2[:7]}) {
		t.Errorf("gate rows %v", got)
	}
}
