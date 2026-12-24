package horde

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// gateRig is the send rig with an accepted claim and a fake claude first on PATH. The fake appends one line per run to
// claude.log (kind and argv), keeps each prompt, fails for a kind that has fail-<kind> and answers answer-<kind>.
type gateRig struct {
	*sendRig
}

const (
	gateReviewAnswer = "- F1 | important | a.go:1 | x -> y\n- F2 | minor | b.go:2 | p -> q\n  when p is empty\nVerdict: fix first\nVerified: the diff"
	gateRiskAnswer   = "a.go: an empty input is not refused"
)

func newGateRig(t *testing.T, review string) *gateRig {
	t.Helper()
	r := &gateRig{newSendRig(t, "claude")}
	testkit.Executable(t, filepath.Join(r.bin, "claude"), `#!/bin/sh
f=$(mktemp "$FAKE/prompt.XXXXXX")
cat > "$f"
if grep -q 'most likely wrong' "$f"; then k=risk; else k=$(sed -n 's/.*as the \([a-z-]*\) reviewer.*/\1/p' "$f" | head -1); fi
mv "$f" "$f.$k"
echo "$k deck=${AGENTDECK_INSTANCE_ID:-unset} headless=${HORDE_HEADLESS:-unset} nomemory=${CLAUDE_CODE_DISABLE_AUTO_MEMORY:-unset} dir=$(pwd -P) $*" > "$f.log"
cat "$f.log" >> "$FAKE/claude.log" # one write: a long line echoed by two runs at once interleaves
[ -f "$FAKE/fail-$k" ] && { echo boom >&2; exit 1; }
[ -f "$FAKE/slow-$k" ] && { sleep 30 & echo $! > "$FAKE/child-$k"; exec sleep 30; }
[ -f "$FAKE/move-$k" ] && git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m moved
sid=$(basename "$f" | tr -c 'A-Za-z0-9\n' -)
d="$CLAUDE_CONFIG_DIR/projects/$(pwd -P | tr -c 'A-Za-z0-9\n' -)"
mkdir -p "$d"
if [ -f "$FAKE/transcript-$k" ]; then cp "$FAKE/transcript-$k" "$d/$sid.jsonl"
elif [ ! -f "$FAKE/notranscript-$k" ]; then # by default the run reads the range and the merges its prompt names
	c=$(grep -o 'git diff [0-9a-f]*\.\.[0-9a-f]*' "$f.$k" | head -1)
	printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"%s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"diff --git a/b.txt b/b.txt"}]}}\n' "$c" > "$d/$sid.jsonl"
	grep -o 'git show --remerge-diff [0-9a-f]*' "$f.$k" | while read -r c; do
		printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"%s"}}]}}\n{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":false,"content":"diff --git a/b.txt b/b.txt"}]}}\n' "$c"
	done >> "$d/$sid.jsonl"
fi
sed "s/^{/{\"session_id\":\"$sid\",/" "$FAKE/answer-$k"
`)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	r.answerAs("risk", gateRiskAnswer)
	r.answerAs("reviewer", review)
	r.answerAs("silent-failure", review)
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"),
		"## Checks\nTests: go test ./...\nLint: `go vet ./...`\nDocs: none\n## Review\nReviewer standard (what counts as a defect here): smallest change\n")
	r.setBrief("session", testkit.PkgSpecS)
	r.commitInWorktree("b.txt", "b\n", "feat: b")
	r.claim(0)
	return r
}

// answerAs answers text: the risk list as a free-text result, a reviewer through structured_output when the text is
// in the strict format (structuredAnswer), else as a result without structured_output, which fails the run.
func (r *gateRig) answerAs(kind, text string) {
	r.answerJSON(kind, map[string]any{"result": text, "is_error": false, "subtype": "success"})
}

// structuredAnswer is the reviewer schema's object for a strict-format answer (F lines with indented continuation
// lines or "No findings.", "Verdict: ...", "Verified: ..."); ok false for any other line.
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

// answerJSON writes the result v; a reviewer's strict-format result moves to structured_output, as answerAs says.
func (r *gateRig) answerJSON(kind string, v map[string]any) {
	if text, ok := v["result"].(string); ok && kind != "risk" && v["structured_output"] == nil {
		if s, ok := structuredAnswer(text); ok {
			v["result"], v["structured_output"] = "", s
		}
	}
	testkit.Write(r.t, filepath.Join(r.fake, "answer-"+kind), testkit.JsonLine(r.t, v))
}

func (r *gateRig) setBrief(mode, review string) {
	testkit.Write(r.t, filepath.Join(r.taskDir, "brief.md"), "# Task SD-1: test\nBase: main @ "+r.baseSHA+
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
	testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), testkit.JsonLine(r.t, report.StopCheck{
		OK: true, CheckedAt: time.Now().Add(in).UTC().Format(time.RFC3339Nano), ReportSHA256: report.FileSum(filepath.Join(r.taskDir, "report.json")),
		Tree: r.worktree, Head: r.headSHA, Dirty: dirty,
	}))
}

// leadReview records text as the lead's own report of kind on the head (horde review).
func (r *gateRig) leadReview(kind, text string) {
	r.t.Helper()
	f := filepath.Join(r.t.TempDir(), kind+".md")
	testkit.Write(r.t, f, text+"\n")
	if code, out := horde(r.t, "review", r.taskDir, kind, f); code != 0 {
		r.t.Fatalf("horde review: %d %s", code, out)
	}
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
		all += testkit.Read(r.t, f)
	}
	return all
}

func (r *gateRig) reviews() map[string][]string {
	r.t.Helper()
	rows, err := gate.ReadReviewRows(r.taskDir)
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
	risk := testkit.Read(t, filepath.Join(r.taskDir, "risk-check.md"))
	if !strings.HasPrefix(risk, gate.RiskHeader) || !strings.Contains(risk, gateRiskAnswer) {
		t.Errorf("risk-check.md: %q", risk)
	}
	if row := r.onlyRow(); filepath.Base(row.File) != "risk-check.md" || row.Result != "landed" {
		t.Errorf("%+v", row)
	}
	runs := r.runs()
	if len(runs) != 1 || !strings.HasPrefix(runs[0], "risk deck=unset headless=1 nomemory=1 dir="+r.worktree+" -p --model opus --effort medium ") {
		t.Fatalf("%q", runs)
	}
	for _, want := range []string{"--tools Read,Grep,Glob,Bash ", "--permission-mode dontAsk", "--setting-sources  ", "Bash(git diff:*)", "Bash(git diff*--output*)",
		"Bash(git -C " + r.worktree + " diff:*)", "Bash(git -C*--output*)"} {
		if !strings.Contains(runs[0], want) {
			t.Errorf("argv lacks %q: %s", want, runs[0])
		}
	}
	if strings.Contains(runs[0], "Bash(go ") { // the profile's checks ran before the claim
		t.Errorf("argv allows a check: %s", runs[0])
	}
	if strings.Contains(runs[0], "--json-schema") { // the risk list stays a free-text answer
		t.Errorf("the risk run asks for a schema: %s", runs[0])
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
		if !strings.Contains(testkit.Read(t, file), "Verdict: fix first") {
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
	want := fmt.Sprintf(gate.FixRoundHeader, 1, head)
	for _, kind := range []string{"reviewer", "silent-failure"} {
		want += "\n## " + kind + "\n- [review] F1 | important | a.go:1 | x -> y\n- [review] F2 | minor | b.go:2 | p -> q\n  when p is empty\n"
	}
	if got := testkit.Read(t, fix); got != want {
		t.Errorf("fix-round-1.md:\n%s\nwant:\n%s", got, want)
	}
	if rows := r.rows(); len(rows) != 3 || rows[1].Kind != "fix-round" || rows[1].By != "gate" || rows[1].File != fix || rows[1].Head != head ||
		rows[2].Kind != "message" || rows[2].File != fix || rows[2].Result != "landed" {
		t.Errorf("rows %+v", rows)
	}

	// a claim on the same head after the round: the executor answered without a commit, the lead reads it
	r.claim(2 * time.Second)
	if code, out, last = r.gate(); code != 3 || last != "gate: lead decides (the executor claimed again without a commit after fix-round-1.md; read its answers)" || len(r.runs()) != 3 {
		t.Fatalf("further run: %d %s", code, out)
	}

	next := r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Second)
	r.answerAs("reviewer", testkit.GateClean)
	r.answerAs("silent-failure", testkit.GateClean)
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
		"exit 1":               {func(r *gateRig) { testkit.Write(r.t, filepath.Join(r.fake, "fail-silent-failure"), "") }, "boom"},
		"no structured_output": {func(r *gateRig) { r.answerAs("silent-failure", "looks fine") }, "no structured_output: the answer did not meet the schema (session prompt-"},
		"off the schema": {func(r *gateRig) {
			r.answerJSON("silent-failure", map[string]any{"result": "", "is_error": false, "subtype": "success",
				"structured_output": map[string]any{"files_read": []any{}, "findings": []any{}, "verdict": "maybe", "verified": "x"}})
		}, "no structured_output: the answer did not meet the schema (verdict \"maybe\") (session prompt-"},
		"every call refused": {func(r *gateRig) {
			r.answerJSON("silent-failure", map[string]any{"result": testkit.GateClean, "is_error": false, "subtype": "success",
				"permission_denials": []any{map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "cat a.go"}}, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "/x/a.go"}}}})
			r.transcript("silent-failure", toolCall{"Bash", "git diff " + r.baseSHA + ".." + r.headSHA, false, "", ""}, toolCall{"Read", filepath.Join(r.worktree, "b.txt"), false, "", ""})
		}, "and no Read of a changed file; 2 tool call(s) refused: Bash cat a.go; Read /x/a.go"},
		"no transcript": {func(r *gateRig) { testkit.Write(r.t, filepath.Join(r.fake, "notranscript-silent-failure"), "") }, "the run's transcript is unreadable"},
		"max turns": {func(r *gateRig) {
			r.answerJSON("silent-failure", map[string]any{"result": "Verdict: ship", "is_error": false, "subtype": "error_max_turns"})
		}, "ended with error_max_turns"},
		"timeout": {func(r *gateRig) {
			old := gate.ReviewTimeout
			gate.ReviewTimeout = 8 * time.Second // the other reviewer ends in time on a busy machine too
			r.t.Cleanup(func() { gate.ReviewTimeout = old })
			testkit.Write(r.t, filepath.Join(r.fake, "slow-silent-failure"), "")
		}, "timed out"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateReviewAnswer)
			r.answered()
			tc.arrange(r)
			ended := func() {}
			if name == "timeout" { // it stops the whole group, with a check the agent started
				ended = r.childEnds("silent-failure", gate.ReviewTimeout+4*time.Second, func() {})
			}
			testkit.Write(t, filepath.Join(r.taskDir, "review-silent-failure.md"), "an earlier round's report\n")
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
			ended()
			if runs := r.runs(); len(runs) != 2 || !strings.Contains(runs[0], "--model opus --effort high") {
				t.Errorf("%q", runs)
			}
			os.Remove(filepath.Join(r.fake, "fail-silent-failure"))
			os.Remove(filepath.Join(r.fake, "slow-silent-failure"))
			os.Remove(filepath.Join(r.fake, "transcript-silent-failure"))
			os.Remove(filepath.Join(r.fake, "notranscript-silent-failure"))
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
	testkit.Write(t, filepath.Join(r.fake, "move-reviewer"), "")
	code, out, last := r.gate()
	if code != 2 || last != "gate: incomplete (review reviewer)" || !strings.Contains(out, "moved from the accepted head") {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got) != 0 {
		t.Errorf("a review of a moved tree was recorded: %v", got)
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
			testkit.Write(t, filepath.Join(r.taskDir, "sends.jsonl"), line)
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
	if _, err := gate.RecordReview(r.taskDir, "reviewer", testkit.ReviewFile(t, "Verdict: ship"), old, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.taskDir, "reviews.jsonl")
	testkit.Write(t, p, strings.Replace(testkit.Read(t, p), `"ts":"`, `"ts":"x`, 1))
	r.commitInWorktree("c.txt", "c\n", "c")
	r.claim(3 * time.Second)
	if code, out, _ := r.gate(); code != 2 || !strings.Contains(out, "the files sent since it are unknown") || len(r.runs()) != 0 {
		t.Fatalf("%d %s %q", code, out, r.runs())
	}
}

func TestGateInterruptKillsAgents(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	testkit.Write(t, filepath.Join(r.fake, "slow-reviewer"), "")
	ended := r.childEnds("reviewer", 4*time.Second, func() { syscall.Kill(os.Getpid(), syscall.SIGINT) }) // the agent started, so the gate's signal handler is in place
	start := time.Now()
	code, out, last := r.gate()
	if code != 130 || last != "interrupted" || time.Since(start) > 28*time.Second { // the agent hangs for 30
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got) != 0 {
		t.Errorf("an interrupted review was recorded: %v", got)
	}
	ended()
}

// child waits for the pid of the program the slow fake name started, 0 when none came.
func (r *gateRig) child(name string) (pid int) {
	for end := time.Now().Add(28 * time.Second); pid == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(r.fake, "child-"+name))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	return pid
}

// childEnds calls stop once that program runs; the returned function fails the test when the program lived for longer
// than limit after it. The limit is below the time the gate leaves the pipes open (5 s of an agent, 10 s of horde ship):
// a stop that reaches only the agent itself, or nobody, ends the program no earlier than that.
func (r *gateRig) childEnds(name string, limit time.Duration, stop func()) (check func()) {
	lived := make(chan time.Duration, 1)
	go func() {
		pid := r.child(name)
		stop()
		start := time.Now()
		for pid != 0 && syscall.Kill(pid, 0) == nil && time.Since(start) < 28*time.Second {
			time.Sleep(20 * time.Millisecond)
		}
		if pid == 0 {
			start = time.Time{} // it never ran: over every limit
		}
		lived <- time.Since(start)
	}()
	return func() {
		r.t.Helper()
		if d := <-lived; d > limit {
			r.t.Errorf("a child of the stopped %s ran on for %v", name, d)
		}
	}
}

func TestGateRenameFailureStillRecorded(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	old := gate.RenameFile
	gate.RenameFile = func(string, string) error { return errors.New("disk full") }
	t.Cleanup(func() { gate.RenameFile = old })
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (2 findings)" || !strings.Contains(out, "review reviewer: Verdict: fix first (1 important, 1 minor) "+filepath.Join(r.taskDir, "reviews")) ||
		!strings.Contains(out, "review reviewer: recorded, but "+filepath.Join(r.taskDir, "review-reviewer.md")+" could not be written (disk full); the report is in ") {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got["reviewer"]) != 1 {
		t.Errorf("%v", got)
	}
}

func TestGateRefusesBeforeAnyRun(t *testing.T) {
	for name, tc := range map[string]struct {
		arrange func(r *gateRig)
		want    string
	}{
		"dirty":        {func(r *gateRig) { r.stopCheck(0, true) }, "commit first: the stop check saw uncommitted changes"},
		"not accepted": {func(r *gateRig) { testkit.Write(r.t, filepath.Join(r.taskDir, "report.json"), "{}") }, "stop-check.json"},
		"head moved": {func(r *gateRig) {
			testkit.Git(r.t, r.worktree, "commit", "--allow-empty", "-m", "late")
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
	testkit.Write(t, filepath.Join(r.fake, "fail-risk"), "")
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
	r.setBrief("subagent", testkit.PkgSpecS)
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

// Issue 195: a reviewer run sends the embedded schema with --json-schema and its structured_output, rendered in the
// strict format, is the report; a run without structured_output records nothing and names the reason and the run.
func TestGateReviewerAnswersThroughSchema(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (fresh reviewer)")
	r.answered()
	r.answerJSON("reviewer", map[string]any{"result": "ignored text", "is_error": false, "subtype": "success", "structured_output": map[string]any{
		"files_read": []any{map[string]any{"path": "b.txt", "ranges": []any{"1-1"}}, map[string]any{"path": "a.go", "ranges": []any{}}},
		"findings": []any{map[string]any{"file": "a.go", "line": 3, "severity": "important", "scenario": "x -> y\nwhen x is empty"},
			map[string]any{"file": "b.txt", "line": 0, "severity": "minor", "scenario": "p -> q"}},
		"verdict": "fix first", "verified": "the diff\nand b.txt"}})
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (2 findings)" || !strings.Contains(out, "review reviewer: Verdict: fix first (1 important, 1 minor)") {
		t.Fatalf("%d %s", code, out)
	}
	want := "- F1 | important | a.go:3 | x -> y\n  when x is empty\n- F2 | minor | b.txt | p -> q\nVerdict: fix first\nVerified: the diff and b.txt (read: b.txt 1-1, a.go)\n"
	if got := testkit.Read(t, filepath.Join(r.taskDir, "review-reviewer.md")); got != want {
		t.Errorf("review-reviewer.md:\n%q\nwant\n%q", got, want)
	}
	schema := strings.TrimSpace(testkit.Read(t, "../gate/templates/review.schema.json"))
	if runs := r.runs(); len(runs) != 1 || !strings.HasPrefix(runs[0], "reviewer ") || !strings.HasSuffix(runs[0], " --json-schema "+schema) {
		t.Errorf("%q", runs)
	}

	// the next claim's run answers without structured_output: nothing recorded, the reason and the run named
	r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(4 * time.Second)
	r.answerAs("reviewer", gateReviewAnswer+"\nmore prose")
	before := r.reviews()
	code, out, last = r.gate()
	if code != 2 || last != "gate: incomplete (review reviewer)" || !strings.Contains(out, "review reviewer: failed (no structured_output: the answer did not meet the schema (session prompt-") ||
		!strings.Contains(out, ", transcript ") {
		t.Fatalf("%d %s", code, out)
	}
	if got := r.reviews(); len(got["reviewer"]) != len(before["reviewer"]) {
		t.Errorf("a failed run was recorded: %v", got)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "review-reviewer.md")); err == nil {
		t.Error("a failed run left review-reviewer.md")
	}
}
