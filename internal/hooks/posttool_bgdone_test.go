package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// bgTranscriptFile holds the probe's transcript lines (Claude Code 2.1.345, 2026-12-11, paths redacted): direct Bash
// calls moved to the background after a 3 s timeout that exited 0 (toolu_018r..., notified mid-turn as a queued_command
// attachment) and 1 (toolu_01K5..., notified as its own user turn), one stopped with TaskStop (toolu_01R6..., never
// notified), and a REPL $ call that exited 0 (repl_c532..., user turn).
var bgTranscriptFile, _ = filepath.Abs(filepath.Join("testdata", "transcript-bg-notifications.jsonl"))

const (
	bgDoneID    = "toolu_018rG9E72mjS1ZGNnTgkegGR"
	bgFailedID  = "toolu_01K5Z4o8txrLrcwCLBud8zc7"
	bgStoppedID = "toolu_01R6qULLAw9c8ATtSvfQnEun"
	bgReplID    = "repl_c532d638-8f2e-41ae-b128-35e7e4abc129"
	bgInBgID    = "toolu_01Y27wJFxMQFPibekA1FTcQL" // run_in_background true, exit 0 (second probe)
	bgSubID     = "toolu_018k1PgtHQVte6PBuNEo3xTf" // a subagent's call, exit 0: transcript-bg-subagent.jsonl
	bgSubAgent  = "af3fc437389fc1d05"
	bgClearID   = "toolu_01QDsAyatLw8JJFtK4AYSckJ" // exit 0, notified after /clear: transcript-bg-after-clear.jsonl
)

// Absolute, as bgTranscriptFile: CheckFixture changes the working directory.
var (
	bgSubFile, _   = filepath.Abs(filepath.Join("testdata", "transcript-bg-subagent.jsonl"))
	bgClearFile, _ = filepath.Abs(filepath.Join("testdata", "transcript-bg-after-clear.jsonl"))
)

// fakeNotification is the text of a completion with exit code 0 for id.
func fakeNotification(id string) string {
	return "<task-notification>\n<task-id>bfake</task-id>\n<tool-use-id>" + id + "</tool-use-id>\n<output-file>/x</output-file>\n" +
		"<status>completed</status>\n<summary>Background command \"go test ./...\" completed (exit code 0)</summary>\n</task-notification>"
}

func bgTranscript(t *testing.T, extra ...any) string {
	t.Helper()
	data := testkit.Read(t, bgTranscriptFile)
	for _, l := range extra {
		data += testkit.JsonLine(t, l) + "\n"
	}
	p := filepath.Join(t.TempDir(), "transcript.jsonl")
	testkit.Write(t, p, data)
	return p
}

func bgCheckReport(t *testing.T, taskDir string) {
	t.Helper()
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"task_id": "T1", "status": "success", "summary": "done",
 "stages": [{"name": "spec_vs_code_check", "status": "done", "evidence": "read"}, {"name": "implement", "status": "done"}, {"name": "checks", "status": "done"}],
 "done_when": [{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": ""},
  {"check": "the thing works", "kind": "behaviour", "result": "pass", "evidence": "saw it"},
  {"check": "none", "kind": "behaviour", "result": "pass", "evidence": "no smoke"}],
 "changed_files": [], "decisions_made": [], "deviations": [], "shared_file_requests": [], "residual_risk": [], "reading_list": [], "lessons": []}`)
}

// bgProblems records one backgrounded "go test ./..." call with id whose transcript is tr and returns report check's
// problems; edit runs before the call, mut changes the event, after runs between the call and the check.
func bgProblems(t *testing.T, id, tr string, edit func(mainDir string), mut func(ev map[string]any), after func()) string {
	t.Helper()
	mainDir, taskDir := testkit.CheckFixture(t)
	if edit != nil {
		edit(mainDir)
	}
	ev := autoBGEvent(t, mainDir, "go test ./...")
	ev["tool_use_id"] = id
	ev["transcript_path"] = tr
	if mut != nil {
		mut(ev)
	}
	hookRun(t, "post-tool", testkit.Event(ev))
	if after != nil {
		after()
	}
	bgCheckReport(t, taskDir)
	return strings.Join(report.ReportProblems(taskDir, []string{bgLedger(mainDir)}, false, mainDir), "\n")
}

func TestBackgroundRunCountsOnlyWithACompletionExitZero(t *testing.T) {
	typed := testkit.UserLine(fakeNotification("toolu_TYPED")) // no task-notification origin: typed by a person
	inToolResult := testkit.UserLine([]any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_X", "content": fakeNotification("toolu_INRESULT")}})
	assistant := map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": fakeNotification("toolu_ASSIST")}}}}
	queued := map[string]any{"type": "queue-operation", "operation": "enqueue", "content": fakeNotification("toolu_QUEUE")}
	noMode := map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "prompt": fakeNotification("toolu_NOMODE"), "origin": map[string]any{"kind": "task-notification"}}}
	crlf := map[string]any{"type": "user", "origin": map[string]any{"kind": "task-notification"},
		"message": map[string]any{"role": "user", "content": strings.ReplaceAll(fakeNotification("toolu_CRLF"), "\n", "\r\n") + "\r\ntrailing text"}}
	cases := []struct {
		name, id string
		extra    []any
		want     string // "" means the check passes; else a part of the refusal after "ran in the background"
	}{
		{"exit 0, notified mid-turn", bgDoneID, nil, ""},
		{"exit 0, REPL $ call notified as a turn", bgReplID, nil, ""},
		{"exit 1", bgFailedID, nil, "status failed, exit code 1"},
		{"stopped with TaskStop", bgStoppedID, nil, "no completion with exit 0 recorded"},
		{"a proof naming another tool_use_id", "toolu_ANOTHER", nil, "no completion with exit 0 recorded"},
		{"a notification typed by a person", "toolu_TYPED", []any{typed}, "no completion with exit 0 recorded"},
		{"a notification inside a tool result", "toolu_INRESULT", []any{inToolResult}, "no completion with exit 0 recorded"},
		{"a notification in an assistant text", "toolu_ASSIST", []any{assistant}, "no completion with exit 0 recorded"},
		{"a notification in a queue-operation row", "toolu_QUEUE", []any{queued}, "no completion with exit 0 recorded"},
		{"a queued_command attachment without commandMode", "toolu_NOMODE", []any{noMode}, "no completion with exit 0 recorded"},
		{"run_in_background, exit 0", bgInBgID, nil, ""},
		{"CRLF line ends and text after the closing tag", "toolu_CRLF", []any{crlf}, ""},
	}
	for _, c := range cases {
		problems := bgProblems(t, c.id, bgTranscript(t, c.extra...), nil, nil, nil)
		if c.want == "" {
			if strings.Contains(problems, "done_when[0]") {
				t.Errorf("%s: want a pass, got %q", c.name, problems)
			}
			continue
		}
		if !strings.Contains(problems, "done_when[0]") || !strings.Contains(problems, "ran in the background") || !strings.Contains(problems, c.want) {
			t.Errorf("%s: want a background refusal naming %q, got %q", c.name, c.want, problems)
		}
	}
}

func TestBackgroundRunWithoutTranscriptStaysRefused(t *testing.T) {
	problems := bgProblems(t, bgDoneID, filepath.Join(t.TempDir(), "missing.jsonl"), nil, nil, nil)
	if !strings.Contains(problems, "ran in the background; run it in the foreground") {
		t.Errorf("an unreadable transcript proves nothing, got %q", problems)
	}
}

// The check's time is the call's start: a file changed before the call moved to the background voids it.
func TestBackgroundPassDatesFromTheCallStart(t *testing.T) {
	problems := bgProblems(t, bgDoneID, bgTranscript(t), func(mainDir string) {
		testkit.Write(t, filepath.Join(mainDir, "a.txt"), "changed\n")
		past := time.Now().Add(-time.Second) // after the start (2969 ms before the event), before the event
		if err := os.Chtimes(filepath.Join(mainDir, "a.txt"), past, past); err != nil {
			t.Fatal(err)
		}
	}, nil, nil)
	if !strings.Contains(problems, "a.txt changed at") {
		t.Errorf("a change while the call ran must void it, got %q", problems)
	}
}

func TestBackgroundRowKeepsTranscriptAndStart(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	before := time.Now()
	ev := autoBGEvent(t, mainDir, "go test ./...")
	ev["transcript_path"] = "/x/t.jsonl"
	row := postToolRow(t, mainDir, ev)
	ts, err := time.Parse(time.RFC3339Nano, row["ts"].(string))
	if err != nil || row["transcript"] != "/x/t.jsonl" || !ts.Before(before.Add(-2*time.Second)) {
		t.Errorf("a bg row keeps the transcript path and the call's start (duration_ms 2969 before the event): %v", row)
	}
}

// A subagent's call is notified only in the subagent's own transcript; the event names the parent's.
func TestBackgroundRunOfASubagentIsFoundInItsTranscript(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "sess.jsonl")
	testkit.Write(t, parent, testkit.Read(t, bgTranscriptFile))
	if err := os.MkdirAll(filepath.Join(dir, "sess", "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "sess", "subagents", "agent-"+bgSubAgent+".jsonl"), testkit.Read(t, bgSubFile))
	problems := bgProblems(t, bgSubID, parent, nil, func(ev map[string]any) { ev["agent_id"] = bgSubAgent }, nil)
	if strings.Contains(problems, "done_when[0]") {
		t.Errorf("want a pass, got %q", problems)
	}
}

// After /clear the completion lands in the new session's transcript next to the old one.
func TestBackgroundRunNotifiedAfterClearIsFound(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.jsonl")
	testkit.Write(t, old, testkit.Read(t, bgTranscriptFile))
	problems := bgProblems(t, bgClearID, old, nil, nil, func() {
		testkit.Write(t, filepath.Join(dir, "new.jsonl"), testkit.Read(t, bgClearFile))
	})
	if strings.Contains(problems, "done_when[0]") {
		t.Errorf("want a pass, got %q", problems)
	}
}

// Without duration_ms the timeout dates the start; without either the row can never prove a check.
func TestBackgroundRowStartWithoutDuration(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	before := time.Now()
	ev := autoBGEvent(t, mainDir, "go test ./...")
	ev["transcript_path"] = "/x/t.jsonl"
	delete(ev, "duration_ms")
	row := postToolRow(t, mainDir, ev)
	ts, err := time.Parse(time.RFC3339Nano, row["ts"].(string))
	if err != nil || row["transcript"] != "/x/t.jsonl" || !ts.Before(before.Add(-1900*time.Millisecond)) {
		t.Errorf("timedOutAfterMs (2000) dates the start: %v", row)
	}
	problems := bgProblems(t, bgDoneID, bgTranscript(t), nil, func(ev map[string]any) {
		delete(ev, "duration_ms")
		delete(ev["tool_response"].(map[string]any), "timedOutAfterMs")
	}, nil)
	if !strings.Contains(problems, "no call id, transcript or start time") {
		t.Errorf("a bg row without a start never proves a check, got %q", problems)
	}
}
