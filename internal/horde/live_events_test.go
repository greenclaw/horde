package horde

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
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
	return testkit.Event(m)
}

var (
	liveFailure = map[string]any{"error": "Exit code 1", "is_interrupt": false}
	liveSuccess = map[string]any{"tool_response": map[string]any{"stdout": "", "stderr": "", "interrupted": false, "isImage": false, "noOutputExpected": false}}
)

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
}

func TestCachedDirectoryThatNoLongerExistsIsIgnored(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	sessions := filepath.Join(mainDir, ".horde", "sessions")
	os.MkdirAll(sessions, 0o755)
	gone := filepath.Join(mainDir, ".horde", "tasks", "GONE")
	testkit.Write(t, filepath.Join(sessions, "S6"), gone+"\n")
	ev := testkit.StopEvent(mainDir, testkit.Transcript(t, testkit.UserLine("hello")), testkit.Claim, map[string]any{"session_id": "S6"})
	if _, out := hookRun(t, "stop", ev); out != "" {
		t.Errorf("a stale cache made a non-executor refuse: %q", out)
	}
	testkit.Write(t, filepath.Join(sessions, "S7"), gone+"\n")
	ev = testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, map[string]any{"session_id": "S7"})
	if _, out := hookRun(t, "stop", ev); !strings.Contains(out, "block") {
		t.Errorf("a stale cache hid an executor: %q", out)
	}
}
