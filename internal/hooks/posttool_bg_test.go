package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/report"
	"horde/internal/testkit"
)

// autoBGEvent is the PostToolUse event Claude Code 2.1.340 sent for a Bash call it moved to the background after
// its timeout (testdata, captured 2026-12-09, ids and paths redacted), run in mainDir as command.
func autoBGEvent(t *testing.T, mainDir, command string) map[string]any {
	t.Helper()
	var ev map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, autoBGFile)), &ev); err != nil {
		t.Fatal(err)
	}
	ev["cwd"] = mainDir
	ev["tool_input"].(map[string]any)["command"] = command
	return ev
}

// autoBGFile is absolute: CheckFixture changes the working directory.
var autoBGFile, _ = filepath.Abs(filepath.Join("testdata", "posttool-autobg.json"))

func bgLedger(mainDir string) string {
	return filepath.Join(mainDir, ".horde", "ledger", "REDACTED-SESSION.jsonl")
}

func postToolRow(t *testing.T, mainDir string, ev map[string]any) map[string]any {
	t.Helper()
	os.Remove(bgLedger(mainDir))
	hookRun(t, "post-tool", testkit.Event(ev))
	l := testkit.ReadLedger(t, bgLedger(mainDir))
	if len(l) != 1 {
		t.Fatalf("want one row: %v", l)
	}
	return l[0]
}

func TestAutoBackgroundedCallIsRecordedAsBackground(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	row := postToolRow(t, mainDir, autoBGEvent(t, mainDir, "go test ./..."))
	if row["bg"] != true || row["exit"] != nil {
		t.Errorf("an auto-backgrounded call is bg, without exit: %v", row)
	}
}

func TestBackgroundMarkerInResponse(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	finished := map[string]any{"stdout": "", "stderr": "", "interrupted": false, "isImage": false, "noOutputExpected": false}
	cases := []struct {
		name   string
		resp   map[string]any
		inBG   bool // tool_input.run_in_background
		bg, ok bool
	}{
		{"normal finished call", finished, false, false, true},
		{"run_in_background true", map[string]any{"interrupted": false, "backgroundTaskId": "b1"}, true, true, true},
		{"run_in_background true, bare response", finished, true, true, true},
		{"backgroundedByUser true", map[string]any{"interrupted": false, "backgroundedByUser": true}, false, true, true},
		{"assistantAutoBackgrounded true", map[string]any{"interrupted": false, "assistantAutoBackgrounded": true}, false, true, true},
		{"non-zero number", map[string]any{"interrupted": false, "BackgroundPid": float64(7)}, false, true, true},
		{"interrupted and marked", map[string]any{"interrupted": true, "backgroundTaskId": "b2"}, false, true, false},
		{"false, empty string and zero are no marker", map[string]any{"interrupted": false, "backgroundedByUser": false, "backgroundTaskId": "", "backgroundCount": float64(0)}, false, false, true},
	}
	for _, c := range cases {
		ev := map[string]any{"session_id": "REDACTED-SESSION", "cwd": mainDir, "hook_event_name": "PostToolUse", "tool_name": "Bash",
			"tool_input": map[string]any{"command": "go test ./...", "run_in_background": c.inBG}, "tool_use_id": "toolu_A", "tool_response": c.resp}
		row := postToolRow(t, mainDir, ev)
		if (row["bg"] == true) != c.bg || row["ok"] != c.ok {
			t.Errorf("%s: want bg=%v ok=%v, got %v", c.name, c.bg, c.ok, row)
		}
	}
}

func TestReportCheckRefusesAnAutoBackgroundedRun(t *testing.T) {
	mainDir, taskDir := testkit.CheckFixture(t)
	hookRun(t, "post-tool", testkit.Event(autoBGEvent(t, mainDir, "go test ./...")))
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"task_id": "T1", "status": "success", "summary": "done",
 "stages": [{"name": "spec_vs_code_check", "status": "done", "evidence": "read"}, {"name": "implement", "status": "done"}, {"name": "checks", "status": "done"}],
 "done_when": [{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": ""},
  {"check": "the thing works", "kind": "behaviour", "result": "pass", "evidence": "saw it"},
  {"check": "none", "kind": "behaviour", "result": "pass", "evidence": "no smoke"}],
 "changed_files": [], "decisions_made": [], "deviations": [], "shared_file_requests": [], "residual_risk": [], "reading_list": [], "lessons": []}`)
	problems := strings.Join(report.ReportProblems(taskDir, []string{bgLedger(mainDir)}, false, mainDir), "\n")
	if !strings.Contains(problems, "ran in the background; run it in the foreground") {
		t.Errorf("want the background refusal, got %q", problems)
	}
}
