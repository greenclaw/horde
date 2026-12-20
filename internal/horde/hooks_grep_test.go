package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

const grepBrief = `# Task T1: x
## Stage owners
Spec:               lead (below)
Spec-vs-code check: executor
Implement:          executor
Checks:             executor (every "Done when" line)
Package review:     lead (fresh reviewer)
Fix rounds:         executor (same one)
Live smoke:         lead after integration

## Done when
- §git grep -nw zzzNoSuchWordzzz -- hooks.go§ exits 1
- §grep -q runHook hooks.go§ passes

## If blocked
x
`

func grepFixture(t *testing.T) (mainDir, taskDir string) {
	t.Helper()
	mainDir, _ = testkit.Repo(t)
	taskDir = filepath.Join(mainDir, ".horde", "tasks", "T1")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), strings.ReplaceAll(grepBrief, "§", "`"))
	return mainDir, taskDir
}

func grepReport() map[string]any {
	return map[string]any{
		"task_id": "T1", "status": "success", "summary": "done",
		"stages": []any{
			map[string]any{"name": "spec_vs_code_check", "status": "done", "evidence": "read"},
			map[string]any{"name": "implement", "status": "done"},
			map[string]any{"name": "checks", "status": "done"},
		},
		"done_when": []any{
			map[string]any{"check": "git grep -nw zzzNoSuchWordzzz -- hooks.go", "kind": "command", "result": "pass", "evidence": ""},
			map[string]any{"check": "grep -q runHook hooks.go", "kind": "command", "result": "pass", "evidence": ""},
		},
		"changed_files": []any{}, "decisions_made": []any{}, "deviations": []any{}, "shared_file_requests": []any{},
		"residual_risk": []any{}, "reading_list": []any{}, "lessons": []any{},
	}
}

func noMatchResponse(interp string) map[string]any {
	resp := map[string]any{"stdout": "", "stderr": "", "interrupted": false, "isImage": false, "noOutputExpected": false}
	if interp != "" {
		resp["returnCodeInterpretation"] = interp
	}
	return resp
}

// A no-match exit 1 of the grep family arrives as a successful PostToolUse object event; its
// returnCodeInterpretation is the only trace of the real exit code (captured live, Claude Code 2.1.334:
// git grep -nw zzzNoSuchWordzzz -- hooks.go -> {"interrupted":false,"isImage":false,
// "returnCodeInterpretation":"No matches found","noOutputExpected":false}).
func TestPostToolRecordsNoMatchGrepAsExit1(t *testing.T) {
	mainDir, _ := grepFixture(t)
	cases := []struct {
		name     string
		interp   string
		wantExit any
	}{
		{"grep: no matches", "No matches found", float64(1)},
		{"find: some directories inaccessible", "Some directories were inaccessible", float64(1)},
		{"diff: files differ", "Files differ", float64(1)},
		{"test: condition is false", "Condition is false", float64(1)},
		{"robocopy's exit-0 message records no exit", "No files copied (already in sync)", nil},
		{"a matching grep has no interpretation", "", nil},
	}
	for _, c := range cases {
		os.Remove(ledgerPath(mainDir))
		hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{"tool_response": noMatchResponse(c.interp)}))
		l := testkit.ReadLedger(t, ledgerPath(mainDir))
		if len(l) != 1 || l[0]["ok"] != true || l[0]["exit"] != c.wantExit {
			t.Errorf("%s: %v", c.name, l)
		}
	}
}

// The exit-0 side of the fix: a no-match grep recorded with exit 1 must not prove an exit-0 check
// (before the fix it did, because the event arrives as a success).
func TestNoMatchGrepDoesNotProveAnExit0DoneWhen(t *testing.T) {
	mainDir, taskDir := grepFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{
		"tool_use_id":   "toolu_G1",
		"tool_input":    map[string]any{"command": "git grep -nw zzzNoSuchWordzzz -- hooks.go"},
		"tool_response": noMatchResponse("No matches found"),
	}))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{
		"tool_use_id":   "toolu_G2",
		"tool_input":    map[string]any{"command": "grep -q runHook hooks.go"},
		"tool_response": noMatchResponse("No matches found"),
	}))
	writeReport(t, taskDir, grepReport())
	code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerPath(mainDir), "--fresh", mainDir)
	if code == 0 || !strings.Contains(out, `done_when[1] "grep -q runHook hooks.go": ran only and failed`) {
		t.Errorf("a no-match grep must not prove an exit-0 check: %d %s", code, out)
	}
}

// The same events as the Done-when lines of the brief: a no-match grep proves an "exits 1" check and
// a matching grep (exit 0, no interpretation) still proves an exit-0 check.
func TestNoMatchGrepProvesAnExits1DoneWhen(t *testing.T) {
	mainDir, taskDir := grepFixture(t)
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{
		"tool_use_id":   "toolu_G1",
		"tool_input":    map[string]any{"command": "git grep -nw zzzNoSuchWordzzz -- hooks.go"},
		"tool_response": noMatchResponse("No matches found"),
	}))
	match := noMatchResponse("")
	match["stdout"] = "hooks.go:31:func runHook(name string, in io.Reader, out io.Writer) (code int) {"
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{
		"tool_use_id":   "toolu_G2",
		"tool_input":    map[string]any{"command": "grep -q runHook hooks.go"},
		"tool_response": match,
	}))
	writeReport(t, taskDir, grepReport())
	if code, out := horde(t, "report", "check", taskDir, "--ledger", ledgerPath(mainDir), "--fresh", mainDir); code != 0 {
		t.Errorf("a no-match grep and a matching grep must prove their checks: %d %s", code, out)
	}
}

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
	validWork(t, mainDir, filepath.Join(mainDir, ".horde", "tasks", "T1"), time.Now())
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

func TestSessionAndLedgerRecordsAreOwnerOnly(t *testing.T) {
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
	want := map[string]os.FileMode{"ledger": 0o700, "ledger/S1.jsonl": 0o600, "sessions": 0o700, "sessions/S1": 0o600, "sessions/S1.guard.json": 0o600}
	for _, d := range dumps {
		rel, _ := filepath.Rel(horde, d)
		want[rel] = 0o600
	}
	for name, mode := range want {
		wantMode(t, filepath.Join(horde, name), mode)
	}
	// the refusals above leave no stop check; a passing claim writes one
	validWork(t, mainDir, filepath.Join(horde, "tasks", "T1"), time.Now())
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
	validWork(t, mainDir, filepath.Join(mainDir, ".horde", "tasks", "T1"), time.Now())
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
