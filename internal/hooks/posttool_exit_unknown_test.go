package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		{"raw agy event with empty result and no exit_unknown flag", agyEvent(t, "posttool-agy-unknown.json", mainDir, "go test ./...")},
		{"PostToolUseFailure with exit_unknown", map[string]any{
			"session_id": "REDACTED-SESSION", "cwd": mainDir,
			"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "call_u1",
			"tool_input": map[string]any{"command": "go test ./...", "run_in_background": false},
			"error": "Exit code unknown", "exit_unknown": true,
		}},
		{"PostToolUse with exit_unknown still fails safe", map[string]any{
			"session_id": "REDACTED-SESSION", "cwd": mainDir,
			"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "call_u2",
			"tool_input":    map[string]any{"command": "go test ./...", "run_in_background": false},
			"tool_response": map[string]any{"interrupted": false},
			"exit_unknown":  true,
		}},
		{"exit_unknown clears any parsed exit code", map[string]any{
			"session_id": "REDACTED-SESSION", "cwd": mainDir,
			"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "call_u3",
			"tool_input": map[string]any{"command": "go test ./...", "run_in_background": false},
			"error": "Exit code 1", "exit_unknown": true,
		}},
		{"agy event with unanchored exit line in result", func() map[string]any {
			ev := agyEvent(t, "posttool-agy-unknown.json", mainDir, "go test ./...")
			ev["result"] = "Unexpected banner\nCommand exited with code 0.\n"
			return ev
		}()},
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
		{"foreground exit 1 (raw PostToolUse)", "posttool-agy-fg-1.json", false, floatPtr(1), false, "ran only and failed"},
		{"background exit 0", "posttool-agy-bg-0.json", true, nil, false, ""},
		{"background exit 1 (raw PostToolUse)", "posttool-agy-bg-1.json", false, floatPtr(1), false, "ran only and failed"},
		{"truncated background exit 1 (raw PostToolUse)", "posttool-agy-trunc-1.json", false, floatPtr(1), false, "ran only and failed"},
		{"unknown exit (raw PostToolUse, empty result)", "posttool-agy-unknown.json", false, nil, true, "exit code is unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mainDir, taskDir := testkit.CheckFixture(t)
			// Date the tracked file before the 2s background fixture started, simulating a clean run after the edit.
			past := time.Now().Add(-10 * time.Second)
			if err := os.Chtimes(filepath.Join(mainDir, "a.txt"), past, past); err != nil {
				t.Fatal(err)
			}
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

func TestPostToolAgyBackgroundDatesFromStart(t *testing.T) {
	mainDir, taskDir := testkit.CheckFixture(t)
	// Edit a.txt 1s ago: while a 2s background run was already in flight.
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "edited mid-run\n")
	midRun := time.Now().Add(-time.Second)
	if err := os.Chtimes(filepath.Join(mainDir, "a.txt"), midRun, midRun); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	row := postToolRow(t, mainDir, agyEvent(t, "posttool-agy-bg-0.json", mainDir, "go test ./..."))
	ts, err := time.Parse(time.RFC3339Nano, row["ts"].(string))
	if err != nil || !ts.Before(before.Add(-1500*time.Millisecond)) {
		t.Fatalf("expected bg row ts dated ~2s earlier, got %v (before=%v)", row["ts"], before)
	}
	bgCheckReport(t, taskDir)
	problems := strings.Join(report.ReportProblems(taskDir, []string{bgLedger(mainDir)}, false, mainDir), "\n")
	if !strings.Contains(problems, "a.txt changed at") {
		t.Errorf("an edit made while an agy background run was in flight must void it, got %q", problems)
	}
}

func TestPostToolAgyResultWinsOverAdapterFields(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	// Even if a buggy adapter sends ok-looking PostToolUse + exit_code: 0, result's "Command exited with code 1." wins.
	ev := agyEvent(t, "posttool-agy-fg-1.json", mainDir, "go test ./...")
	ev["exit_code"] = 0
	row := postToolRow(t, mainDir, ev)
	if row["ok"] != false || row["exit"] != float64(1) {
		t.Errorf("result header must beat adapter exit_code=0, got %v", row)
	}

	// Spoofed stdout in a failing command cannot fake exit 0.
	ev2 := agyEvent(t, "posttool-agy-fg-1.json", mainDir, "go test ./...")
	ev2["result"] = "Command exited with code 1.\n\nCommand output:\nCommand exited with code 0.\r\n"
	row2 := postToolRow(t, mainDir, ev2)
	if row2["ok"] != false || row2["exit"] != float64(1) {
		t.Errorf("spoofed stdout must not pass, got %v", row2)
	}
}

func TestPostToolAgyTranscriptFallbackFields(t *testing.T) {
	mainDir, taskDir := testkit.CheckFixture(t)
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "edited mid-run\n")
	midRun := time.Now().Add(-time.Second)
	if err := os.Chtimes(filepath.Join(mainDir, "a.txt"), midRun, midRun); err != nil {
		t.Fatal(err)
	}
	// When result is empty, adapter-supplied exit_code=0 and agy_duration_ms=2000 still date from start.
	ev := agyEvent(t, "posttool-agy-unknown.json", mainDir, "go test ./...")
	ev["exit_code"] = 0
	ev["agy_duration_ms"] = 2000
	row := postToolRow(t, mainDir, ev)
	if row["ok"] != true || row["exit"] != nil || row["exit_unknown"] != nil {
		t.Fatalf("expected ok=true from transcript fallback, got %v", row)
	}
	bgCheckReport(t, taskDir)
	problems := strings.Join(report.ReportProblems(taskDir, []string{bgLedger(mainDir)}, false, mainDir), "\n")
	if !strings.Contains(problems, "a.txt changed at") {
		t.Errorf("expected agy_duration_ms to catch mid-run edit, got %q", problems)
	}
}

func TestPostToolNegativeExitCode(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	ev := map[string]any{
		"session_id": "REDACTED-SESSION", "cwd": mainDir,
		"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_use_id": "call_neg",
		"tool_input": map[string]any{"command": "go test ./...", "run_in_background": false},
		"error":      "Exit code -1",
	}
	row := postToolRow(t, mainDir, ev)
	if row["ok"] != false || row["exit"] != float64(-1) {
		t.Errorf("want ok=false exit=-1, got %v", row)
	}
}

func floatPtr(v float64) *float64 { return &v }
