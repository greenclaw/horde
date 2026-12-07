package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// gateRig is the send rig with an accepted claim and a fake claude first on PATH. The fake appends one line per run to
// claude.log (kind and argv), keeps each prompt, fails for a kind that has fail-<kind> and answers answer-<kind>.
type gateRig struct {
	*sendRig
}

const (
	gateReviewAnswer = "- F1 | important | a.go:1 | x -> y\n- F2 | minor | b.go:2 | p -> q\n  when p is empty\nVerdict: fix first\nVerified: the diff"
	gateClean        = "No findings.\nVerdict: ship\nVerified: the change"
	gateRiskAnswer   = "a.go: an empty input is not refused"
)

func newGateRig(t *testing.T, review string) *gateRig {
	t.Helper()
	r := &gateRig{newSendRig(t, "claude")}
	executable(t, filepath.Join(r.bin, "claude"), `#!/bin/sh
f=$(mktemp "$FAKE/prompt.XXXXXX")
cat > "$f"
if grep -q 'most likely wrong' "$f"; then k=risk; else k=$(sed -n 's/.*as the \([a-z-]*\) reviewer.*/\1/p' "$f" | head -1); fi
mv "$f" "$f.$k"
echo "$k deck=${AGENTDECK_INSTANCE_ID:-unset} dir=$(pwd -P) $*" >> "$FAKE/claude.log"
[ -f "$FAKE/fail-$k" ] && { echo boom >&2; exit 1; }
[ -f "$FAKE/slow-$k" ] && { (sleep 2; touch "$FAKE/late-$k") & exec sleep 30; }
[ -f "$FAKE/move-$k" ] && git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m moved
cat "$FAKE/answer-$k"
`)
	r.answerAs("risk", gateRiskAnswer)
	r.answerAs("reviewer", review)
	r.answerAs("silent-failure", review)
	write(t, filepath.Join(r.mainDir, ".horde", "profile.md"),
		"## Checks\nTests: go test ./...\nLint: `go vet ./...`\nDocs: none\n## Review\nReviewer standard (what counts as a defect here): smallest change\n")
	r.setBrief("session", pkgSpecS)
	r.commitInWorktree("b.txt", "b\n", "feat: b")
	r.claim(0)
	return r
}

func (r *gateRig) answerAs(kind, text string) {
	r.answerJSON(kind, map[string]any{"result": text, "is_error": false, "subtype": "success"})
}

func (r *gateRig) answerJSON(kind string, v map[string]any) {
	write(r.t, filepath.Join(r.fake, "answer-"+kind), jsonLine(r.t, v))
}

func (r *gateRig) setBrief(mode, review string) {
	write(r.t, filepath.Join(r.taskDir, "brief.md"), "# Task SD-1: test\nBase: main @ "+r.baseSHA+
		"\n\n## Run config\nMode: "+mode+"\nMethodology: dev\n\n## Stage owners\nImplement: executor\nPackage review:     "+review+
		"\n\n## Done when\n- Behaviour: it works\n")
}

// claim is the executor claiming completion `in` from now: the report and a passing stop check on the branch head.
func (r *gateRig) claim(in time.Duration) {
	r.t.Helper()
	writeReport(r.t, r.taskDir, map[string]any{
		"task_id": "SD-1", "status": "success", "summary": "done",
		"stages":        []any{map[string]any{"name": "implement", "status": "done"}},
		"done_when":     []any{map[string]any{"check": "it works", "kind": "behaviour", "result": "pass", "evidence": "saw it"}},
		"changed_files": []any{}, "decisions_made": []any{"chose the narrow guard"}, "deviations": []any{}, "shared_file_requests": []any{},
		"residual_risk": []any{}, "reading_list": []any{}, "lessons": []any{},
	})
	r.stopCheck(in, false)
}

func (r *gateRig) stopCheck(in time.Duration, dirty bool) {
	r.t.Helper()
	write(r.t, filepath.Join(r.taskDir, "stop-check.json"), jsonLine(r.t, stopCheck{
		OK: true, CheckedAt: time.Now().Add(in).UTC().Format(time.RFC3339Nano), ReportSHA256: fileSum(filepath.Join(r.taskDir, "report.json")),
		Tree: r.worktree, Head: r.headSHA, Dirty: dirty,
	}))
}

// gate runs `horde gate` and returns the exit code, all output and its last line.
func (r *gateRig) gate(args ...string) (int, string, string) {
	r.t.Helper()
	code, out := horde(r.t, append(append([]string{"gate"}, args...), r.taskDir)...)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return code, out, lines[len(lines)-1]
}

// runs are the claude runs so far, one line each, sorted.
func (r *gateRig) runs() []string {
	b, _ := os.ReadFile(filepath.Join(r.fake, "claude.log"))
	var runs []string
	if s := strings.TrimSpace(string(b)); s != "" {
		runs = strings.Split(s, "\n")
	}
	slices.Sort(runs)
	return runs
}

// prompts are the prompts of every run of kind, joined.
func (r *gateRig) prompts(kind string) string {
	files, _ := filepath.Glob(filepath.Join(r.fake, "prompt.*."+kind))
	var all string
	for _, f := range files {
		all += read(r.t, f)
	}
	return all
}

func (r *gateRig) reviews() map[string][]string {
	r.t.Helper()
	rows, err := readReviewRows(r.taskDir)
	if err != nil {
		r.t.Fatal(err)
	}
	m := map[string][]string{}
	for _, row := range rows {
		m[row.Kind] = append(m[row.Kind], row.Head)
	}
	return m
}

// answered takes the rig past the risk phase: the list is sent and the executor claims again.
func (r *gateRig) answered() {
	r.t.Helper()
	if code, out, _ := r.gate(); code != 0 {
		r.t.Fatalf("risk phase: %d %s", code, out)
	}
	r.claim(2 * time.Second)
	os.Remove(filepath.Join(r.fake, "claude.log"))
}

func TestGateRunsOnePhasePerRun(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	code, out, last := r.gate()
	if code != 0 || last != "gate: risk list sent" || !strings.Contains(out, "risk list: sent") {
		t.Fatalf("%d %s", code, out)
	}
	risk := read(t, filepath.Join(r.taskDir, "risk-check.md"))
	if !strings.HasPrefix(risk, riskHeader) || !strings.Contains(risk, gateRiskAnswer) {
		t.Errorf("risk-check.md: %q", risk)
	}
	if row := r.onlyRow(); filepath.Base(row.File) != "risk-check.md" || row.Result != "landed" {
		t.Errorf("%+v", row)
	}
	runs := r.runs()
	if len(runs) != 1 || !strings.HasPrefix(runs[0], "risk deck=unset dir="+r.worktree+" -p --model opus --effort medium ") {
		t.Fatalf("%q", runs)
	}
	for _, want := range []string{"--tools Read,Grep,Glob,Bash ", "--permission-mode dontAsk", "--setting-sources  ", "Bash(git diff:*)", "Bash(go test ./...)", "Bash(go vet ./...)", "Bash(git diff*--output*)"} {
		if !strings.Contains(runs[0], want) {
			t.Errorf("argv lacks %q: %s", want, runs[0])
		}
	}
	if p := r.prompts("risk"); !strings.Contains(p, "git diff "+r.baseSHA[:7]) || !strings.Contains(p, "b.txt") || strings.Contains(p, "chose the narrow guard") {
		t.Errorf("risk prompt: %s", p)
	}

	if code, out, last = r.gate(); code != 0 || last != "gate: waiting" || !strings.Contains(out, "waiting for the executor's answers to the risk list") || len(r.runs()) != 1 {
		t.Fatalf("waiting: %d %s", code, out)
	}

	r.claim(2 * time.Second)
	code, out, last = r.gate()
	if code != 0 || last != "gate: fix round 1 sent (4 findings)" {
		t.Fatalf("review: %d %s", code, out)
	}
	head := r.headSHA
	if got := r.reviews(); len(got) != 2 || !slices.Equal(got["reviewer"], []string{head}) || !slices.Equal(got["silent-failure"], []string{head}) {
		t.Errorf("%v", got)
	}
	for _, kind := range []string{"reviewer", "silent-failure"} {
		file := filepath.Join(r.taskDir, "review-"+kind+".md")
		if !strings.Contains(read(t, file), "Verdict: fix first") {
			t.Errorf("%s", file)
		}
		if want := "review " + kind + ": Verdict: fix first (1 important, 1 minor) " + file; !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	if runs = r.runs(); len(runs) != 3 || !strings.Contains(runs[0], "--model sonnet --effort high") {
		t.Errorf("%q", runs)
	}
	for _, want := range []string{"chose the narrow guard", "risk-check.md", "smallest change", filepath.Join(r.taskDir, "brief.md"), ".." + head} {
		if !strings.Contains(r.prompts("reviewer"), want) {
			t.Errorf("review prompt lacks %q", want)
		}
	}

	fix := filepath.Join(r.taskDir, "fix-round-1.md")
	want := fmt.Sprintf(fixRoundHeader, 1, head)
	for _, kind := range []string{"reviewer", "silent-failure"} {
		want += "\n## " + kind + "\n- [review] F1 | important | a.go:1 | x -> y\n- [review] F2 | minor | b.go:2 | p -> q\n  when p is empty\n"
	}
	if got := read(t, fix); got != want {
		t.Errorf("fix-round-1.md:\n%s\nwant:\n%s", got, want)
	}
	if rows := r.rows(); len(rows) != 3 || rows[1].Kind != "fix-round" || rows[1].By != "gate" || rows[1].File != fix || rows[1].Head != head ||
		rows[2].Kind != "message" || rows[2].File != fix || rows[2].Result != "landed" {
		t.Errorf("rows %+v", rows)
	}

	// a claim on the same head after the round: the executor answered without a commit, the lead reads it
	if code, out, last = r.gate(); code != 3 || last != "gate: lead decides (the executor claimed again without a commit after fix-round-1.md; read its answers)" || len(r.runs()) != 3 {
		t.Fatalf("further run: %d %s", code, out)
	}

	next := r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Second)
	r.answerAs("reviewer", gateClean)
	r.answerAs("silent-failure", gateClean)
	if code, out, last = r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || len(r.runs()) != 5 {
		t.Fatalf("delta: %d %s", code, out)
	}
	if !strings.Contains(out, "reviewer: Verdict: ship (0 important, 0 minor)") {
		t.Errorf("counts:\n%s", out)
	}
	if got := r.reviews(); !slices.Equal(got["reviewer"], []string{head, next}) {
		t.Errorf("%v", got)
	}
	p := r.prompts("reviewer")
	for _, want := range []string{"git diff " + head + ".." + next, filepath.Join(r.taskDir, "reviews") + "/", fix} {
		if !strings.Contains(p, want) {
			t.Errorf("delta prompt lacks %q", want)
		}
	}
	if len(r.rows()) != 3 {
		t.Errorf("a clean gate wrote rows: %+v", r.rows())
	}
}

func TestGateFailedReviewerRecordsNothingAndIsRepeated(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(r *gateRig)
		why     string
	}{
		"exit 1":     {func(r *gateRig) { write(r.t, filepath.Join(r.fake, "fail-silent-failure"), "") }, "boom"},
		"no verdict": {func(r *gateRig) { r.answerAs("silent-failure", "looks fine") }, "no Verdict: line"},
		"empty":      {func(r *gateRig) { r.answerAs("silent-failure", " ") }, "empty answer"},
		"refused calls": {func(r *gateRig) {
			r.answerJSON("silent-failure", map[string]any{"result": "no findings\nVerdict: ship", "is_error": false, "subtype": "success",
				"permission_denials": []any{map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "cat a.go"}}, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "/x/a.go"}}}})
		}, "2 tool call(s) refused: Bash cat a.go; Read /x/a.go"},
		"max turns": {func(r *gateRig) {
			r.answerJSON("silent-failure", map[string]any{"result": "Verdict: ship", "is_error": false, "subtype": "error_max_turns"})
		}, "ended with error_max_turns"},
		"timeout": {func(r *gateRig) {
			old := reviewTimeout
			reviewTimeout = time.Second
			r.t.Cleanup(func() { reviewTimeout = old })
			write(r.t, filepath.Join(r.fake, "slow-silent-failure"), "")
		}, "timed out"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateReviewAnswer)
			r.answered()
			tc.arrange(r)
			write(t, filepath.Join(r.taskDir, "review-silent-failure.md"), "an earlier round's report\n")
			code, out, last := r.gate("--reviewer-model", "opus")
			if code != 2 || last != "gate: incomplete (review silent-failure)" || !strings.Contains(out, "review silent-failure: failed (") || !strings.Contains(out, tc.why) {
				t.Fatalf("%d %s", code, out)
			}
			if got := r.reviews(); len(got) != 1 || len(got["reviewer"]) != 1 {
				t.Errorf("%v", got)
			}
			if _, err := os.Stat(filepath.Join(r.taskDir, "review-silent-failure.md")); err == nil {
				t.Error("a failed review left a report file that reads as current")
			}
			if name == "timeout" { // the timeout stops the whole group: a check the agent started writes nothing later
				time.Sleep(2500 * time.Millisecond)
				if _, err := os.Stat(filepath.Join(r.fake, "late-silent-failure")); err == nil {
					t.Error("a child of the timed-out agent kept running")
				}
			}
			if runs := r.runs(); len(runs) != 2 || !strings.Contains(runs[0], "--model opus --effort high") {
				t.Errorf("%q", runs)
			}
			os.Remove(filepath.Join(r.fake, "fail-silent-failure"))
			os.Remove(filepath.Join(r.fake, "slow-silent-failure"))
			os.Remove(filepath.Join(r.fake, "claude.log"))
			r.answerAs("silent-failure", gateReviewAnswer)
			if code, out, _ = r.gate(); code != 0 || len(r.runs()) != 1 || !strings.HasPrefix(r.runs()[0], "silent-failure ") {
				t.Fatalf("second run: %d %s %q", code, out, r.runs())
			}
		})
	}
}

func TestGateTreeMovedDuringReview(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)") // one reviewer: with two, one may finish before the other moves the tree
	r.answered()
	write(t, filepath.Join(r.fake, "move-reviewer"), "")
	code, out, last := r.gate()
	if code != 2 || last != "gate: incomplete (review reviewer)" || !strings.Contains(out, "moved from the accepted head") {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got) != 0 {
		t.Errorf("a review of a moved tree was recorded: %v", got)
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

func TestGateRecordFailureLeavesNoReportFile(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	reviews := filepath.Join(r.taskDir, "reviews")
	if err := os.Mkdir(reviews, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(reviews, 0o700) })
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(out, "review reviewer: failed (") {
		t.Fatalf("%d %s", code, out)
	}
	if left, _ := filepath.Glob(filepath.Join(r.taskDir, "review-*")); len(left) != 0 {
		t.Errorf("files left: %v", left)
	}
}

func TestGateUnreadableSendsRow(t *testing.T) {
	for name, line := range map[string]string{
		"not json": "{broken\n",
		"bad time": `{"at":"yesterday","kind":"message","file":"/x/risk-check.md","result":"landed"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateReviewAnswer)
			write(t, filepath.Join(r.taskDir, "sends.jsonl"), line)
			code, out, last := r.gate()
			if code != 2 || last != "gate: incomplete (risk list: sends.jsonl unreadable)" || !strings.Contains(out, "1 unreadable row(s)") || len(r.runs()) != 0 || len(r.sends()) != 0 {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

func TestGateDeltaNeedsReadableEarlierReview(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	old := r.headSHA
	if _, err := recordReview(r.taskDir, "reviewer", reviewFile(t, "Verdict: ship"), old, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.taskDir, "reviews.jsonl")
	write(t, p, strings.Replace(read(t, p), `"ts":"`, `"ts":"x`, 1))
	r.commitInWorktree("c.txt", "c\n", "c")
	r.claim(3 * time.Second)
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(out, "the files sent since it are unknown") || len(r.runs()) != 0 {
		t.Fatalf("%d %s %q", code, out, r.runs())
	}
}

func TestGateToolRules(t *testing.T) {
	allow, _, checks, err := toolRules([]byte("Tests: `go test ./...` (as CI)\nLint: none\nDocs: None yet\n"))
	if err != nil || !slices.Equal(checks, []string{"go test ./..."}) || slices.Contains(allow, "Bash(none)") {
		t.Errorf("%v %q %q", err, checks, allow)
	}
	if _, _, _, err := toolRules([]byte("Lint: golangci-lint run ./*\n")); err == nil || !strings.Contains(err.Error(), "golangci-lint run ./*") {
		t.Errorf("a * command was not refused: %v", err)
	}
	r := newGateRig(t, gateReviewAnswer)
	write(t, filepath.Join(r.mainDir, ".horde", "profile.md"), "Tests: go test ./x*\n")
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "contains *") || len(r.runs()) != 0 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestGateInterruptKillsAgents(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	write(t, filepath.Join(r.fake, "slow-reviewer"), "")
	go func() {
		for len(r.runs()) == 0 { // the agent started, so the gate's signal handler is in place
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	start := time.Now()
	code, out, last := r.gate()
	if code != 130 || last != "interrupted" || time.Since(start) > 10*time.Second {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got) != 0 {
		t.Errorf("an interrupted review was recorded: %v", got)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(r.fake, "late-reviewer")); err == nil {
		t.Error("a child of the interrupted agent kept running")
	}
}

func TestGateRenameFailureStillRecorded(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	old := renameFile
	renameFile = func(string, string) error { return errors.New("disk full") }
	t.Cleanup(func() { renameFile = old })
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (2 findings)" || !strings.Contains(out, "review reviewer: Verdict: fix first (1 important, 1 minor) "+filepath.Join(r.taskDir, "reviews")) ||
		!strings.Contains(out, "review reviewer: recorded, but "+filepath.Join(r.taskDir, "review-reviewer.md")+" could not be written (disk full); the report is in ") {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got["reviewer"]) != 1 {
		t.Errorf("%v", got)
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

func TestGateRefusesBeforeAnyRun(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(r *gateRig)
		want    string
	}{
		"dirty":        {func(r *gateRig) { r.stopCheck(0, true) }, "commit first: the stop check saw uncommitted changes"},
		"not accepted": {func(r *gateRig) { write(r.t, filepath.Join(r.taskDir, "report.json"), "{}") }, "stop-check.json"},
		"head moved": {func(r *gateRig) {
			git(r.t, r.worktree, "commit", "--allow-empty", "-m", "late")
		}, "moved from the accepted head"},
		"bad review line": {func(r *gateRig) { r.setBrief("session", "somebody") }, "Package review"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateReviewAnswer)
			tc.arrange(r)
			code, out, _ := r.gate()
			if code != 1 || !strings.Contains(out, tc.want) || len(r.runs()) != 0 {
				t.Fatalf("%d %s %q", code, out, r.runs())
			}
		})
	}
}

func TestGateRiskNotProducedOrDelivered(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	write(t, filepath.Join(r.fake, "fail-risk"), "")
	code, out, last := r.gate()
	if code != 2 || !strings.HasPrefix(last, "gate: incomplete (risk list: ") || !strings.Contains(last, "boom") || !strings.Contains(out, "risk list: failed (") {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "risk-check.md")); err == nil {
		t.Fatal("a failed run wrote risk-check.md")
	}
	os.Remove(filepath.Join(r.fake, "fail-risk"))
	r.delivery(`{"state":"failed","reason":"composer gone"}`)
	if code, out, last = r.gate(); code != 2 || !strings.Contains(last, "composer gone") {
		t.Fatalf("undelivered: %d %s", code, out)
	}
	r.delivery(`{"state":"landed"}`)
	if code, out, last = r.gate(); code != 0 || last != "gate: risk list sent" || len(r.runs()) != 2 { // the file is not produced again
		t.Fatalf("resend: %d %s %q", code, out, r.runs())
	}
}

func TestGateSubagentMode(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("subagent", pkgSpecS)
	if code, out, _ := r.gate("--risk-delivered"); code != 1 {
		t.Fatalf("no risk file yet: %d %s", code, out)
	}
	code, out, last := r.gate()
	if code != 2 || !strings.HasPrefix(last, "send risk-check.md to the executor with SendMessage, then run horde gate --risk-delivered ") || len(r.sends()) != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out, _ = r.gate("--risk-delivered"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out, last = r.gate(); code != 0 || last != "gate: waiting" || len(r.runs()) != 1 {
		t.Fatalf("%d %s", code, out)
	}
}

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

func TestGateOnePerTask(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	f, err := os.OpenFile(filepath.Join(r.taskDir, "gate.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "a gate is already running for SD-1") || len(r.runs()) != 0 {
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
		if fixRoundFile.MatchString(filepath.Base(row.File)) {
			row.At = at.Add(d).UTC().Format(time.RFC3339)
		}
		line, _ := json.Marshal(row)
		b.Write(append(line, '\n'))
	}
	write(r.t, filepath.Join(r.taskDir, "sends.jsonl"), b.String())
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
	write(t, filepath.Join(r.taskDir, "decision-round-3.md"), "mostly [execution]: go on\n")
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
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-1.md")); err != nil {
		t.Fatal("the undelivered round was not kept")
	}
	r.delivery(`{"state":"landed"}`)
	if code, out, last = r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" || len(r.runs()) != 2 || r.gateRounds() != 1 {
		t.Fatalf("resend: %d %s %q", code, out, r.runs())
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-2.md")); err == nil {
		t.Error("the resend wrote a new round")
	}
}

// A run that died between the gate's row and its file: the next run writes that round, with no second row.
func TestGateFixRoundRowWithoutFile(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	if err := appendSendRow(r.taskDir, sendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "fix-round", File: filepath.Join(r.taskDir, "fix-round-1.md"), Head: r.headSHA, Result: "written", By: "gate"}); err != nil {
		t.Fatal(err)
	}
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" || r.gateRounds() != 1 {
		t.Fatalf("%d %s %d", code, out, r.gateRounds())
	}
}

func TestGateLeadDecides(t *testing.T) {
	freeform := read(t, "testdata/review-freeform-fix-first.md")
	for name, tc := range map[string]struct {
		arrange func(r *gateRig)
		want    string
	}{
		"free-form report": {func(r *gateRig) { r.answerAs("reviewer", freeform) }, "unparsed review reviewer: GATE-1 silent-failure review (read-only)"},
		"no findings, fix first": {func(r *gateRig) { r.answerAs("silent-failure", "No findings.\nVerdict: fix first") },
			"unparsed review silent-failure: Verdict: fix first"},
		"a draft of the lead": {func(r *gateRig) { write(r.t, filepath.Join(r.taskDir, "fix-round-1.md"), "- [fix] mine\n") },
			"fix-round-1.md was never delivered and horde gate did not write it: send it or remove it"},
		"subagent": {func(r *gateRig) { r.setBrief("subagent", pkgSpecS) }, "Mode: subagent: send the findings to the executor with SendMessage yourself"},
		"round delivered on an unknown head": {func(r *gateRig) {
			fix := filepath.Join(r.taskDir, "fix-round-1.md")
			write(r.t, fix, "- [fix] mine\n")
			if err := appendSendRow(r.taskDir, sendRow{At: time.Now().UTC().Format(time.RFC3339), Kind: "message", File: fix, Result: "landed"}); err != nil {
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
		if p := parseReview(read(t, f)); p.bad == "" {
			t.Errorf("%s parsed: %+v", f, p)
		}
	}
	for answer, want := range map[string]string{ // findings or "bad: <line>"
		"No findings.\nVerdict: ship\nVerified: x":                                          "0",
		"\nNo findings.\n\nVerdict: ship\n":                                                 "0",
		"- F1 | important | a.go:1 | x\n\n- F2 | Minor | b.go | y\nVerdict: fix first":      "2",
		"- F1 | minor | a.go | x\n  more\n\tand more\nVerdict: ship\nVerified: x\nanything": "1",
		"No findings.\nVerdict: fix first":                                                  "bad: Verdict: fix first",
		"- F1 | important | a.go:1 | x":                                                     "bad: no Verdict line",
		"Verdict: ship":                                                                     "bad: no findings part before Verdict: ship",
		"Findings\n- F1 | important | a.go:1 | x\nVerdict: fix first":                       "bad: Findings",
		"- F1 | a.go:1 | x\nVerdict: fix first":                                             "bad: - F1 | a.go:1 | x",
		"- F1 | high | a.go:1 | x\nVerdict: fix first":                                      "bad: - F1 | high | a.go:1 | x",
		"- F1 | important | <file>:<line> | x\nVerdict: fix first":                          "bad: - F1 | important | <file>:<line> | x",
		"  indented first\nVerdict: ship":                                                   "bad:   indented first",
		"No findings.\n- F1 | minor | a.go | x\nVerdict: ship":                              "bad: - F1 | minor | a.go | x",
		"- F1 | minor | a.go | x\nNo findings.\nVerdict: ship":                              "bad: No findings.",
		"- F1 | minor | a.go | x\n**Verdict:** fix first":                                   "bad: **Verdict:** fix first",
		"- F1 | minor | a.go | x\nVerdict: fix first (F1 only)":                             "bad: Verdict: fix first (F1 only)",
		"no findings\nVerdict: ship":                                                        "bad: no findings",
		"- F1 | minor | a.go | x\n - F2 | minor | b.go | y\nVerdict: fix first":             "bad:  - F2 | minor | b.go | y",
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
