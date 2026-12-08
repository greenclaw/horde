package horde

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"horde/internal/testkit"
)

// Events shaped on the real ones in .horde/tasks/S3-LIVE/live-events/ (ids and paths replaced).
func liveEvent(mainDir, hook string, extra map[string]any) string {
	m := map[string]any{
		"session_id": "S1", "cwd": mainDir, "hook_event_name": hook, "tool_name": "Bash",
		"tool_input":  map[string]any{"command": "go test ./...", "description": "run the tests"},
		"tool_use_id": "toolu_A", "duration_ms": 32,
	}
	for k, v := range extra {
		m[k] = v
	}
	return event(m)
}

var (
	liveFailure = map[string]any{"error": "Exit code 1", "is_interrupt": false}
	liveFailed  = map[string]any{"tool_response": "Error: Exit code 1"}
	liveSuccess = map[string]any{"tool_response": map[string]any{"stdout": "", "stderr": "", "interrupted": false, "isImage": false, "noOutputExpected": false}}
)

func ledgerPath(mainDir string) string { return filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl") }

func checkLedger(t *testing.T, mainDir, taskDir string) (int, string) {
	t.Helper()
	writeReport(t, taskDir, goodReport())
	return horde(t, "report", "check", taskDir, "--ledger", ledgerPath(mainDir), "--fresh", mainDir)
}

// Decision 1.
func TestPostToolOkOnlyForAnObjectResponse(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	cases := []struct {
		name  string
		extra map[string]any
		ok    bool
		exit  any
	}{
		{"real success object", liveSuccess, true, nil},
		{"interrupted object", map[string]any{"tool_response": map[string]any{"stdout": "", "interrupted": true}}, false, nil},
		{"real failed string", liveFailed, false, float64(1)},
		{"exit code after a prefix", map[string]any{"tool_response": "Error: Exit code 127\nnot found"}, false, float64(127)},
		{"string without exit code", map[string]any{"tool_response": "fine"}, false, nil},
		{"exit code only in a later line", map[string]any{"tool_response": "fine\nExit code 3"}, false, nil},
	}
	for _, c := range cases {
		os.Remove(ledgerPath(mainDir))
		hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", c.extra))
		l := testkit.ReadLedger(t, ledgerPath(mainDir))
		if len(l) != 1 || l[0]["ok"] != c.ok || l[0]["exit"] != c.exit {
			t.Errorf("%s: %v", c.name, l)
		}
		if l[0]["id"] != "toolu_A" {
			t.Errorf("%s: the line records tool_use_id as id: %v", c.name, l)
		}
	}
}

// Decision 2.
func TestBackgroundRunProvesNothing(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	ev := liveEvent(mainDir, "PostToolUse", map[string]any{
		"tool_input":    map[string]any{"command": "go test ./...", "run_in_background": true},
		"tool_response": liveSuccess["tool_response"],
	})
	hookRun(t, "post-tool", ev)
	if l := testkit.ReadLedger(t, ledgerPath(mainDir)); len(l) != 1 || l[0]["bg"] != true {
		t.Fatalf("a background call is recorded with bg: %v", l)
	}
	code, out := checkLedger(t, mainDir, taskDir)
	if code == 0 || !strings.Contains(out, "ran in the background; run it in the foreground") {
		t.Errorf("%d %s", code, out)
	}
	os.Remove(ledgerPath(mainDir))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", liveSuccess))
	if l := testkit.ReadLedger(t, ledgerPath(mainDir)); l[0]["bg"] != nil {
		t.Errorf("a foreground call has no bg: %v", l)
	}
}

// Decision 3.
func TestFailedLineCancelsPassingLinesWithTheSameID(t *testing.T) {
	now := time.Now()
	line := func(ok bool, id string) string {
		b, _ := json.Marshal(map[string]any{"ts": now.Format(time.RFC3339Nano), "ok": ok, "cmd": "go test ./...", "id": id})
		return string(b) + "\n"
	}
	cases := []struct {
		name  string
		lines []string
		pass  bool
	}{
		{"failed first", []string{line(false, "A"), line(true, "A")}, false},
		{"failed last", []string{line(true, "A"), line(false, "A")}, false},
		{"failed in between", []string{line(true, "A"), line(false, "A"), line(true, "A")}, false},
		{"another id still proves", []string{line(false, "A"), line(true, "B")}, true},
		{"empty ids do not cancel", []string{line(false, ""), line(true, "")}, true},
	}
	for _, c := range cases {
		code, out := ledgerOutcome(t, c.lines...)
		if (code == 0) != c.pass {
			t.Errorf("%s: %d %s", c.name, code, out)
		}
	}
}

// Decision 5: the real pair in the real order.
func TestRealFailingPairIsNotProof(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", liveFailed))
	code, out := checkLedger(t, mainDir, taskDir)
	if code == 0 || !strings.Contains(out, "failed") {
		t.Errorf("a failed command counted as proof: %d %s", code, out)
	}
}

func TestRealSuccessEventIsProof(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", liveSuccess))
	if code, out := checkLedger(t, mainDir, taskDir); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

// Decision 4.
func TestDebugEventsAreKeptOnlyWhenTheDirectoryExistsAndStopAt500(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	dir := filepath.Join(mainDir, ".horde", "debug-events")
	files := func() int { e, _ := os.ReadDir(dir); return len(e) }
	ev := liveEvent(mainDir, "PostToolUse", liveSuccess)

	hookRun(t, "post-tool", ev)
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the hook must not create the debug directory")
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hookRun(t, "post-tool", ev)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", liveFailure))
	if files() != 2 {
		t.Fatalf("want 2 raw events, got %d", files())
	}
	var raw map[string]any
	entries, _ := os.ReadDir(dir)
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(dir, entries[0].Name()))), &raw); err != nil || raw["tool_use_id"] != "toolu_A" {
		t.Errorf("the file holds the raw event: %v %v", raw, err)
	}
	for i := files(); i < 500; i++ {
		testkit.Write(t, filepath.Join(dir, fmt.Sprintf("fill-%d.json", i)), "{}")
	}
	if code, _ := hookRun(t, "post-tool", ev); code != 0 || files() != 500 {
		t.Errorf("stops at 500 files: code %d files %d", code, files())
	}
}

func TestDebugEventsNeverFailTheHook(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	dir := filepath.Join(mainDir, ".horde", "debug-events")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	code, out := hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", liveSuccess))
	if code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
	if l := testkit.ReadLedger(t, ledgerPath(mainDir)); len(l) != 1 {
		t.Errorf("the ledger line is still written: %v", l)
	}
}

// Round 2, item 1: the newest run decides.
func TestNewestRunDecides(t *testing.T) {
	now := time.Now()
	line := func(age time.Duration, ok bool, id string, extra map[string]any) string {
		m := map[string]any{"ts": now.Add(age).Format(time.RFC3339Nano), "ok": ok, "cmd": "go test ./...", "id": id}
		for k, v := range extra {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		return string(b) + "\n"
	}
	cases := []struct {
		name  string
		lines []string
		want  string // "" = passes
	}{
		{"pass then newer failure", []string{line(-time.Minute, true, "A", nil), line(0, false, "B", nil)}, "its last run failed; run it again after fixing"},
		{"same, file order reversed", []string{line(0, false, "B", nil), line(-time.Minute, true, "A", nil)}, "its last run failed; run it again after fixing"},
		{"failure then newer pass", []string{line(-time.Minute, false, "A", nil), line(0, true, "B", nil)}, ""},
		{"never passed, failed", []string{line(0, false, "A", nil)}, "ran only and failed"},
		{"failed and background: failed wins", []string{line(0, false, "A", map[string]any{"bg": true})}, "ran only and failed"},
		{"background alone", []string{line(0, true, "A", map[string]any{"bg": true})}, "ran in the background; run it in the foreground"},
		{"background in an earlier group", []string{line(0, true, "A", map[string]any{"bg": true, "cmd": "go test ./... ; echo hi"})}, "ran in the background; run it in the foreground"},
		{"background newer than a pass leaves the pass", []string{line(-time.Minute, true, "A", nil), line(0, true, "B", map[string]any{"bg": true})}, ""},
	}
	for _, c := range cases {
		code, out := ledgerOutcome(t, c.lines...)
		if c.want == "" && code != 0 || c.want != "" && (code == 0 || !strings.Contains(out, c.want)) {
			t.Errorf("%s: %d %s", c.name, code, out)
		}
	}
}

func TestSuccessThenRealFailingPairIsNotProof(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{"tool_use_id": "toolu_A", "tool_response": liveSuccess["tool_response"]}))
	time.Sleep(5 * time.Millisecond)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", map[string]any{"tool_use_id": "toolu_B", "error": "Exit code 1"}))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{"tool_use_id": "toolu_B", "tool_response": "Error: Exit code 1"}))
	if code, out := checkLedger(t, mainDir, taskDir); code == 0 {
		t.Errorf("an old pass hid a newer failure: %s", out)
	}
}

// Round 2, item 5.
func TestResponseObjectShapes(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	for _, c := range []struct {
		resp any
		ok   bool
	}{{map[string]any{}, true}, {map[string]any{"interrupted": true}, false}, {map[string]any{"interrupted": false}, true}} {
		os.Remove(ledgerPath(mainDir))
		hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{"tool_response": c.resp}))
		if l := testkit.ReadLedger(t, ledgerPath(mainDir)); l[0]["ok"] != c.ok {
			t.Errorf("%v: %v", c.resp, l)
		}
	}
}

// Round 2, item 3 and 4.
func TestWrapperAttributeMayContainGreaterThan(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	text := `<teammate-message teammate_id="x" summary="a > b">` + "\n" + launchText(mainDir, "T1") + "\n</teammate-message>"
	if got, ok := executorTask(transcript(t, userLine(text)), mainDir); !ok || got != taskDir {
		t.Errorf("%q %v", got, ok)
	}
}

func TestCachedDirectoryThatNoLongerExistsIsIgnored(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	sessions := filepath.Join(mainDir, ".horde", "sessions")
	os.MkdirAll(sessions, 0o755)
	gone := filepath.Join(mainDir, ".horde", "tasks", "GONE")
	testkit.Write(t, filepath.Join(sessions, "S6"), gone+"\n")
	ev := stopEvent(mainDir, transcript(t, userLine("hello")), claim, map[string]any{"session_id": "S6"})
	if _, out := hookRun(t, "stop", ev); out != "" {
		t.Errorf("a stale cache made a non-executor refuse: %q", out)
	}
	testkit.Write(t, filepath.Join(sessions, "S7"), gone+"\n")
	ev = stopEvent(mainDir, execTranscript(t, mainDir), claim, map[string]any{"session_id": "S7"})
	if _, out := hookRun(t, "stop", ev); !strings.Contains(out, "block") {
		t.Errorf("a stale cache hid an executor: %q", out)
	}
}
