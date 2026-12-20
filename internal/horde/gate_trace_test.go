package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

const unverifiedHead = "check each against the code or a live probe you can run read-only"

// traceRows are the reviews.jsonl rows, read without the gate's type, so this test also builds on Base.
func traceRows(t *testing.T, path string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(testkit.Read(t, path)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		rows = append(rows, m)
	}
	return rows
}

// a gate run names each agent's session id and transcript; reviewers get the brief's unverified decisions; horde
// status shows the transcripts (GATE-TRACE).
func TestGateRecordsTranscriptsAndUnverifiedDecisions(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	unverified := "- The exempt list matches agent-deck --help (UNVERIFIED - check first)"
	brief := testkit.Read(t, filepath.Join(r.taskDir, "brief.md"))
	brief = strings.Replace(brief, "\n## Run config", "\n## Decisions already made (do not revisit)\n"+unverified+
		"\n- Rows keep old fields\n\n## Scope\n- unverified in another section\n\n## Run config", 1)
	testkit.Write(t, filepath.Join(r.taskDir, "brief.md"), brief)
	r.answered()

	var risk map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.taskDir, "risk.json"))), &risk); err != nil {
		t.Fatal(err)
	}
	if sid, _ := risk["session_id"].(string); sid == "" || risk["transcript"] != filepath.Join(r.riskTranscriptDir(), sid+".jsonl") {
		t.Errorf("risk.json: %v", risk)
	}

	if code, out, _ := r.gate(); code != 0 {
		t.Fatalf("review: %d %s", code, out)
	}
	var transcripts []string
	for _, row := range traceRows(t, filepath.Join(r.taskDir, "reviews.jsonl")) {
		sid, _ := row["session_id"].(string)
		tr, _ := row["transcript"].(string)
		if sid == "" || filepath.Base(tr) != sid+".jsonl" {
			t.Errorf("row %v", row)
			continue
		}
		if _, err := os.Stat(tr); err != nil {
			t.Errorf("transcript: %v", err)
		}
		transcripts = append(transcripts, tr)
	}
	p := r.prompts("reviewer")
	if !strings.Contains(p, unverifiedHead) || !strings.Contains(p, unverified) || strings.Contains(p, "Rows keep old fields") || strings.Contains(p, "another section") {
		t.Errorf("reviewer prompt: %s", p)
	}

	_, out := horde(t, "status", r.taskDir)
	for _, tr := range append(transcripts, risk["transcript"].(string)) {
		if !strings.Contains(out, tr) {
			t.Errorf("status lacks %s:\n%s", tr, out)
		}
	}
}

func (r *gateRig) riskTranscriptDir() string {
	real, _ := filepath.EvalSymlinks(r.worktree)
	return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			return c
		}
		return '-'
	}, real))
}

// a brief without an unverified decision adds no heading to the reviewer prompt
func TestGateNoUnverifiedHeading(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.answered()
	if code, out, _ := r.gate(); code != 0 {
		t.Fatalf("review: %d %s", code, out)
	}
	if p := r.prompts("reviewer"); p == "" || strings.Contains(p, unverifiedHead) {
		t.Errorf("reviewer prompt: %s", p)
	}
}

// a reviewer run that fails names its session and transcript, so the run can still be audited (fix round 1, F2)
func TestGateFailedRunNamesTranscript(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.answered()
	testkit.Write(t, filepath.Join(r.fake, "notranscript-reviewer"), "")
	code, out, _ := r.gate()
	dir := r.riskTranscriptDir()
	if code != 2 || !strings.Contains(out, "review reviewer: failed (") || !strings.Contains(out, ", transcript "+dir+string(filepath.Separator)) {
		t.Fatalf("%d %s", code, out)
	}
}

// fix round 2: a run that exits 1 with an error result, and a risk run whose tree moved, name session and transcript
func TestGateFailedRunTraceOnExitAndMovedTree(t *testing.T) {
	t.Run("exit 1 with an error result", func(t *testing.T) {
		r := newGateRig(t, testkit.GateClean)
		r.answered()
		testkit.Executable(t, filepath.Join(r.bin, "claude"), "#!/bin/sh\ncat >/dev/null\n"+
			`echo '{"type":"result","subtype":"error_max_turns","is_error":true,"session_id":"sid-x1"}'`+"\nexit 1\n")
		code, out, _ := r.gate()
		if code != 2 || !strings.Contains(out, "claude -p failed: ") || !strings.Contains(out, "(session sid-x1, transcript "+r.riskTranscriptDir()) {
			t.Fatalf("%d %s", code, out)
		}
	})
	t.Run("risk run, tree moved", func(t *testing.T) {
		r := newGateRig(t, testkit.GateClean)
		testkit.Write(t, filepath.Join(r.fake, "move-risk"), "")
		code, out, _ := r.gate()
		if code != 2 || !strings.Contains(out, "during the risk list (session ") || !strings.Contains(out, ", transcript "+r.riskTranscriptDir()) {
			t.Fatalf("%d %s", code, out)
		}
	})
}
