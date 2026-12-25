package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestStopIgnoresBriefOfAnotherRepository(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	other, otherTask := testkit.TaskFixture(t)
	code, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, other), testkit.Claim, nil))
	if code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(otherTask, "stop-check.json")); err == nil {
		t.Error("a stop check was written into another repository")
	}
	// the same with a report that passes there: still nothing written
	writeReport(t, otherTask, goodReport())
	writeReport(t, filepath.Join(mainDir, ".horde", "tasks", "T1"), goodReport())
	hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, other), testkit.Claim, map[string]any{"session_id": "S2"}))
	if _, err := os.Stat(filepath.Join(otherTask, "stop-check.json")); err == nil {
		t.Error("a passing stop check was written into another repository")
	}
}

func TestStopRecognisesExecutorThroughSymlink(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(mainDir, link); err != nil {
		t.Fatal(err)
	}
	for session, c := range map[string][2]string{"S1": {link, mainDir}, "S2": {mainDir, link}} { // cwd, launch path
		_, out := hookRun(t, "stop", testkit.StopEvent(c[0], testkit.ExecTranscript(t, c[1]), testkit.Claim, map[string]any{"session_id": session}))
		if !strings.Contains(out, "block") || !strings.Contains(out, filepath.Base(taskDir)) {
			t.Errorf("cwd %s brief under %s: %q", c[0], c[1], out)
		}
	}
}

func TestSessionRecordsAreOwnerOnly(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	horde := filepath.Join(mainDir, ".horde")
	if err := os.MkdirAll(filepath.Join(horde, "debug-events"), 0o755); err != nil {
		t.Fatal(err)
	}
	hookRun(t, "post-tool", testkit.Event(map[string]any{"session_id": "S1", "cwd": mainDir, "hook_event_name": "PostToolUse",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}, "tool_response": map[string]any{}}))
	hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, nil))
	dumps, _ := filepath.Glob(filepath.Join(horde, "debug-events", "*.json"))
	if len(dumps) == 0 {
		t.Fatal("no debug event")
	}
	want := map[string]os.FileMode{"sessions": 0o700, "sessions/S1": 0o600, "sessions/S1.guard.json": 0o600}
	for _, d := range dumps {
		rel, _ := filepath.Rel(horde, d)
		want[rel] = 0o600
	}
	for name, mode := range want {
		wantMode(t, filepath.Join(horde, name), mode)
	}
	// the refusals above leave no stop check; a passing claim writes one
	writeReport(t, filepath.Join(horde, "tasks", "T1"), goodReport())
	hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, nil))
	wantMode(t, filepath.Join(horde, "tasks", "T1", "stop-check.json"), 0o600)
}

func wantMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Error(err)
		return
	}
	if fi.Mode().Perm() != mode {
		t.Errorf("%s: mode %o, want %o", path, fi.Mode().Perm(), mode)
	}
}

// A cache written before the own-checkout rule may point into another repository: it is not an answer.
func TestStopDistrustsCachedForeignTask(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	other, otherTask := testkit.TaskFixture(t)
	if err := os.MkdirAll(filepath.Join(mainDir, ".horde", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(mainDir, ".horde", "sessions", "S1"), otherTask+"\n")
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, other), testkit.Claim, nil))
	if out != "" {
		t.Errorf("%q", out)
	}
	writeReport(t, otherTask, goodReport())
	writeReport(t, filepath.Join(mainDir, ".horde", "tasks", "T1"), goodReport())
	hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, other), testkit.Claim, nil))
	if _, err := os.Stat(filepath.Join(otherTask, "stop-check.json")); err == nil {
		t.Error("a stop check was written into another repository")
	}
}

func TestStopRecognisesBriefPathInAnotherLetterCase(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	upper := filepath.Join(filepath.Dir(mainDir), strings.ToUpper(filepath.Base(mainDir)))
	if _, err := os.Stat(upper); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	if _, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, upper), testkit.Claim, nil)); !strings.Contains(out, "block") {
		t.Errorf("%q", out)
	}
}
