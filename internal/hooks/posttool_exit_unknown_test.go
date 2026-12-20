package hooks

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/report"
	"horde/internal/testkit"
)

var agyTestdataDir, _ = filepath.Abs("testdata")

func agyEvent(t *testing.T, file, mainDir, command string) map[string]any {
	t.Helper()
	var ev map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(agyTestdataDir, file))), &ev); err != nil {
		t.Fatal(err)
	}
	ev["cwd"] = mainDir
	ev["tool_input"].(map[string]any)["command"] = command
	return ev
}

func TestPostToolExitUnknownRecorded(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	cases := []struct {
		name string
		ev   map[string]any
	}{
		{"PostToolUseFailure with exit_unknown", agyEvent(t, "posttool-agy-unknown.json", mainDir, "go test ./...")},
		{"PostToolUse with exit_unknown still fails safe", map[string]any{
			"session_id": "REDACTED-SESSION", "cwd": mainDir,
			"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "call_u2",
			"tool_input": map[string]any{"command": "go test ./...", "run_in_background": false},
			"tool_response": map[string]any{"interrupted": false},
			"exit_unknown": true,
		}},
		{"exit_unknown clears any parsed exit code", map[string]any{
			"session_id": "REDACTED-SESSION", "cwd": mainDir,
			"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "call_u3",
			"tool_input": map[string]any{"command": "go test ./...", "run_in_background": false},
			"error": "Exit code 1", "exit_unknown": true,
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			row := postToolRow(t, mainDir, c.ev)
			if row["ok"] != false || row["exit"] != nil || row["exit_unknown"] != true {
				t.Errorf("want ok=false exit=nil exit_unknown=true, got %v", row)
			}
		})
	}
}

func TestPostToolAgyFixturesAndReportCheck(t *testing.T) {
	cases := []struct {
		name        string
		file        string
		wantOK      bool
		wantExit    *float64
		wantUnknown bool
		wantProblem string // empty means accepted
	}{
		{"foreground exit 0", "posttool-agy-fg-0.json", true, nil, false, ""},
		{"foreground exit 1", "posttool-agy-fg-1.json", false, floatPtr(1), false, "ran only and failed"},
		{"background exit 0", "posttool-agy-bg-0.json", true, nil, false, ""},
		{"background exit 1", "posttool-agy-bg-1.json", false, floatPtr(1), false, "ran only and failed"},
		{"unknown exit", "posttool-agy-unknown.json", false, nil, true, "exit code is unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mainDir, taskDir := testkit.CheckFixture(t)
			ev := agyEvent(t, c.file, mainDir, "go test ./...")
			row := postToolRow(t, mainDir, ev)
			if row["ok"] != c.wantOK {
				t.Errorf("ok=%v, want %v (row=%v)", row["ok"], c.wantOK, row)
			}
			if c.wantExit == nil {
				if row["exit"] != nil {
					t.Errorf("exit=%v, want nil", row["exit"])
				}
			} else if got, ok := row["exit"].(float64); !ok || got != *c.wantExit {
				t.Errorf("exit=%v, want %v", row["exit"], *c.wantExit)
			}
			if (row["exit_unknown"] == true) != c.wantUnknown {
				t.Errorf("exit_unknown=%v, want %v", row["exit_unknown"], c.wantUnknown)
			}
			bgCheckReport(t, taskDir)
			problems := strings.Join(report.ReportProblems(taskDir, []string{bgLedger(mainDir)}, false, mainDir), "\n")
			if c.wantProblem == "" {
				if strings.Contains(problems, "done_when[0]") {
					t.Errorf("want pass, got %q", problems)
				}
				return
			}
			if !strings.Contains(problems, "done_when[0]") || !strings.Contains(problems, c.wantProblem) {
				t.Errorf("want problem containing %q, got %q", c.wantProblem, problems)
			}
		})
	}
}

func TestPostToolNegativeExitCode(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	ev := map[string]any{
		"session_id": "REDACTED-SESSION", "cwd": mainDir,
		"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "call_neg",
		"tool_input": map[string]any{"command": "go test ./...", "run_in_background": false},
		"error": "Exit code -1",
	}
	row := postToolRow(t, mainDir, ev)
	if row["ok"] != false || row["exit"] != float64(-1) {
		t.Errorf("want ok=false exit=-1, got %v", row)
	}
}

func floatPtr(v float64) *float64 { return &v }
