package horde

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

func jsonl(lines ...any) string {
	var sb strings.Builder
	for _, l := range lines {
		b, _ := json.Marshal(l)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func userLine(content any) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
}

func launchText(mainDir, id string) string {
	return "Task " + id + ": do it. Brief: " + filepath.Join(mainDir, ".horde", "tasks", id, "brief.md")
}

func transcript(t *testing.T, lines ...any) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	testkit.Write(t, p, jsonl(lines...))
	return p
}

func TestExecutorDetection(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	launch := launchText(mainDir, "T1")
	reviewer := "You review. Brief (the spec for this task): " + filepath.Join(taskDir, "brief.md") + " Report: x"
	mismatch := "Task T2: x. Brief: " + filepath.Join(taskDir, "brief.md")
	blocks := []any{map[string]any{"type": "text", "text": "Task T1: go. "}, map[string]any{"type": "text", "text": "Brief: " + filepath.Join(taskDir, "brief.md")}}
	wrap := `<teammate-message teammate_id="team-lead" summary="Fix ledger for real events">` + "\n"
	meta := map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": "caveat: local commands"}}
	rel := "Task T1: x. Brief: .horde/tasks/T1/brief.md"
	t.Setenv("HOME", filepath.Dir(mainDir))
	tilde := "Task T1: x. Brief: ~/main/.horde/tasks/T1/brief.md"
	pre := []any{map[string]any{"type": "queue-operation"}, map[string]any{"type": "summary", "summary": "Task T1: x Brief: " + filepath.Join(taskDir, "brief.md")}, map[string]any{"type": "assistant"}}
	cases := []struct {
		name  string
		lines []any
		want  bool
	}{
		{"launch form", []any{userLine(launch)}, true},
		{"with envelope", []any{userLine("[agent-deck from:d45-1795]\n" + launch)}, true},
		{"envelope and spaces", []any{userLine("  [agent-deck from:x] \n\n " + launch)}, true},
		{"teammate wrapper", []any{userLine(wrap + launch + "\nRead the brief.\n</teammate-message>")}, true},
		{"teammate wrapper, spaces and envelope", []any{userLine("  [agent-deck from:x]\n" + wrap + "\n " + launch)}, true},
		{"envelope inside the wrapper", []any{userLine(wrap + "[agent-deck from:x] " + launch)}, true},
		{"teammate-wrapped reviewer prompt", []any{userLine(wrap + "Fresh package review. Brief (the spec): " + filepath.Join(taskDir, "brief.md") + "\n</teammate-message>")}, false},
		{"block list content", []any{userLine(blocks)}, true},
		{"lines before the first user message", append(pre, userLine(launch)), true},
		{"meta user lines are skipped", []any{meta, userLine(launch)}, true},
		{"backticked path", []any{userLine("Task T1: x. Brief: `" + filepath.Join(taskDir, "brief.md") + "`")}, true},
		{"bold path", []any{userLine("Task T1: x. Brief: **" + filepath.Join(taskDir, "brief.md") + "**")}, true},
		{"quoted path", []any{userLine(`Task T1: x. Brief: "` + filepath.Join(taskDir, "brief.md") + `".`)}, true},
		{"markdown link", []any{userLine("Task T1: x. Brief: [brief](" + filepath.Join(taskDir, "brief.md") + ")")}, true},
		{"tilde path", []any{userLine(tilde)}, true},
		{"relative path is resolved against the main checkout", []any{userLine(rel)}, true},
		{"relative path with ./", []any{userLine("Task T1: x. Brief: ./.horde/tasks/T1/brief.md")}, true},
		{"brief that does not exist", []any{userLine("Task T9: x. Brief: " + filepath.Join(mainDir, ".horde", "tasks", "T9", "brief.md"))}, false},
		{"reviewer prompt naming the brief", []any{userLine(reviewer)}, false},
		{"task and brief ids differ", []any{userLine(mismatch)}, false},
		{"launch text in a later message only", []any{userLine("hello"), userLine(launch)}, false},
		{"no user message", []any{map[string]any{"type": "assistant"}}, false},
		{"launch form not at the start", []any{userLine("Please. " + launch)}, false},
	}
	for _, c := range cases {
		got, ok := executorTask(transcript(t, c.lines...), mainDir)
		if ok != c.want || (ok && got != taskDir) {
			t.Errorf("%s: got (%q, %v), want executor=%v", c.name, got, ok, c.want)
		}
	}
	if _, ok := executorTask("/nonexistent", mainDir); ok {
		t.Error("an unreadable transcript is not an executor")
	}
}

// Code Mode's REPL $ calls fire Bash tool events whose tool_use_id starts with "repl_"; the shapes below are
// copied from live events of session 5c6a3217 on 2026-12-01 (Claude Code 2.1.332), so a Done-when command run
// through the REPL $ helper is recorded and proves exactly like a Bash call.
func TestPostToolRecordsCodeModeREPL(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	cmd := "grep -n -E 'tool_name|\"Bash\"|REPL' '/repo/hooks.go'"
	success := map[string]any{
		"tool_use_id": "repl_f5ca382d-8515-4f52-96c4-9144bbb3867f",
		"tool_input":  map[string]any{"command": cmd},
		"tool_response": map[string]any{"stdout": "185:\tif str(ev, \"tool_name\") != \"Bash\" || hook != \"PostToolUse\" && hook != \"PostToolUseFailure\" {",
			"stderr": "", "interrupted": false, "isImage": false, "noOutputExpected": false},
	}
	// the success event sent twice: the two events of one call share the id, one row
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", success))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", success))
	rows := testkit.ReadLedger(t, ledgerPath(mainDir))
	if len(rows) != 1 {
		t.Fatalf("one call, one row: %v", rows)
	}
	row := rows[0]
	if row["cmd"] != cmd || row["ok"] != true || row["id"] != "repl_f5ca382d-8515-4f52-96c4-9144bbb3867f" ||
		row["tree"] != mainDir || row["exit"] != nil || row["bg"] != nil {
		t.Errorf("the command is recorded exactly as the $ template produced it: %v", row)
	}
	// a $ check run proves a Done-when command like a Bash run
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUse", map[string]any{
		"tool_use_id": "repl_8bd084aa-76bf-4edb-bae0-b4c06a80b5a4", "tool_input": map[string]any{"command": "go test ./..."},
		"tool_response": success["tool_response"],
	}))
	if code, out := checkLedger(t, mainDir, taskDir); code != 0 {
		t.Errorf("a REPL row does not prove a Done-when command: %d %s", code, out)
	}
	// a failing $ call is recorded with its exit code, like a failing Bash call
	os.Remove(ledgerPath(mainDir))
	hookRun(t, "post-tool", liveEvent(mainDir, "PostToolUseFailure", map[string]any{
		"tool_use_id": "repl_ad69a0e3-25c5-4be5-8089-a582f53c4345",
		"tool_input":  map[string]any{"command": "which gemini agy antigravity codex kimi pax"},
		"error":       "Exit code 1\ngemini not found", "is_interrupt": false,
	}))
	rows = testkit.ReadLedger(t, ledgerPath(mainDir))
	if len(rows) != 1 || rows[0]["ok"] != false || rows[0]["exit"] != float64(1) {
		t.Errorf("failure row: %v", rows)
	}
	if code, _ := checkLedger(t, mainDir, taskDir); code == 0 {
		t.Error("a failed $ run must not prove the check")
	}
}

// stop hook -------------------------------------------------------------------

func stopEvent(mainDir, tr, last string, extra map[string]any) string {
	m := map[string]any{"session_id": "S1", "transcript_path": tr, "cwd": mainDir, "hook_event_name": "Stop", "last_assistant_message": last}
	for k, v := range extra {
		m[k] = v
	}
	return event(m)
}

func execTranscript(t *testing.T, mainDir string) string {
	return transcript(t, userLine(launchText(mainDir, "T1")), map[string]any{"type": "assistant"})
}

const claim = "All done. Report: /x/.horde/tasks/T1/report.json"

func decision(t *testing.T, out string) (string, string) {
	t.Helper()
	var d struct{ Decision, Reason string }
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("not a decision: %q", out)
	}
	return d.Decision, d.Reason
}

func TestStopBlocksClaimWithMissingReport(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	code, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), claim, nil))
	if code != 0 {
		t.Fatal(code)
	}
	d, reason := decision(t, out)
	for _, want := range []string{filepath.Join(taskDir, "report.json"), "horde report new " + taskDir, "horde report check " + taskDir + " --session S1 --fresh " + mainDir} {
		if d != "block" || !strings.Contains(reason, want) {
			t.Errorf("reason lacks %q: %s", want, reason)
		}
	}
}

func TestStopPassesWhenOnlyAskingAQuestion(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	for _, msg := range []string{"Which of the two options do you want?", "Waiting for the lead.", "Partial status: 3 of 5 done.", "===AGENTDECK_DONE=== status=error"} {
		if code, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), msg, nil)); code != 0 || out != "" {
			t.Errorf("%q: %d %q", msg, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(taskDir, "stop-check.json")); err == nil {
		t.Error("a question turn writes nothing")
	}
}

func TestStopBlocksAgentDeckSentinel(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	_, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), "finished\n===AGENTDECK_DONE=== status=ok", nil))
	if d, _ := decision(t, out); d != "block" {
		t.Error(out)
	}
}

func TestStopIgnoresNonExecutors(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	rev := transcript(t, userLine("Review. Brief (spec): "+filepath.Join(taskDir, "brief.md")))
	if code, out := hookRun(t, "stop", stopEvent(mainDir, rev, claim, nil)); code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
}

// the answer is cached per key in .horde/sessions/.
func TestExecutorAnswerIsCached(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	tr := execTranscript(t, mainDir)
	hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil))
	if got := strings.TrimSpace(testkit.Read(t, filepath.Join(mainDir, ".horde", "sessions", "S1"))); got != taskDir {
		t.Errorf("cache: %q", got)
	}
	os.Remove(tr)
	if _, out := hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil)); !strings.Contains(out, "block") {
		t.Error("cached executor answer was not used")
	}
	rev := transcript(t, userLine("hello"))
	hookRun(t, "stop", stopEvent(mainDir, rev, claim, map[string]any{"session_id": "S2"}))
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "sessions", "S2")); err == nil {
		t.Error("a negative answer must not be cached")
	}
	// a "none" left by an older binary is treated as absent
	os.WriteFile(filepath.Join(mainDir, ".horde", "sessions", "S3"), []byte("none\n"), 0o644)
	if _, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), claim, map[string]any{"session_id": "S3"})); !strings.Contains(out, "block") {
		t.Error("a cached 'none' from an older binary hid an executor")
	}
}

func TestSubagentStopUsesAgentKeyAndTranscript(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	ev := stopEvent(mainDir, "/nonexistent", claim, map[string]any{"hook_event_name": "SubagentStop", "agent_id": "A1", "agent_type": "general-purpose",
		"agent_transcript_path": execTranscript(t, mainDir)})
	_, out := hookRun(t, "stop", ev)
	if d, reason := decision(t, out); d != "block" || !strings.Contains(reason, "--session S1") {
		t.Error(out)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "sessions", "A1")); err != nil {
		t.Error("cache key must be agent_id:", err)
	}
}

func validWork(t *testing.T, mainDir, taskDir string, passAt time.Time) {
	writeReport(t, taskDir, goodReport())
	os.MkdirAll(filepath.Join(mainDir, ".horde", "ledger"), 0o755)
	testkit.Write(t, filepath.Join(mainDir, ".horde", "ledger", "S1.jsonl"), ledgerLine(t, passAt, true, "go test ./..."))
}

func TestStopAcceptsValidReportAndRecordsIt(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(mainDir, "a.txt"), old, old)
	validWork(t, mainDir, taskDir, time.Now())
	code, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), claim, nil))
	if code != 0 || out != "" {
		t.Fatalf("%d %q", code, out)
	}
	var sc map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "stop-check.json"))), &sc); err != nil {
		t.Fatal(err)
	}
	if sc["report_sha256"] != report.FileSum(filepath.Join(taskDir, "report.json")) || sc["report_sha256"] == "" {
		t.Errorf("the stop check records the hash of the report it checked: %v", sc)
	}
	if sc["ok"] != true || sc["key"] != "S1" || sc["session"] != "S1" || sc["checked_at"] == nil {
		t.Errorf("%v", sc)
	}
}

func TestStopBlocksWhenAFileChangedAfterTheCheckPassed(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "changed\n")
	validWork(t, mainDir, taskDir, time.Now().Add(-time.Hour))
	_, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), claim, nil))
	if _, reason := decision(t, out); !strings.Contains(reason, "a.txt") {
		t.Error(out)
	}
}

func TestLoopGuardGivesUpAfterThreeIdenticalBlocks(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	tr := execTranscript(t, mainDir)
	for i := 1; i <= 3; i++ {
		if _, out := hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil)); !strings.Contains(out, "block") {
			t.Fatalf("block %d: %q", i, out)
		}
	}
	if code, out := hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil)); code != 0 || out != "" {
		t.Fatalf("4th: %d %q", code, out)
	}
	var sc map[string]any
	json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "stop-check.json"))), &sc)
	if sc["gave_up"] != true || sc["problems"] == nil {
		t.Errorf("%v", sc)
	}
	// giving up is not acceptance: the lead's --accept stays red.
	writeReport(t, taskDir, goodReport())
	if code, out := horde(t, "report", "check", taskDir, "--accept"); code != 1 || !strings.Contains(out, "gave up") {
		t.Errorf("%d %s", code, out)
	}
	// a later valid claim replaces it.
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(mainDir, "a.txt"), old, old)
	validWork(t, mainDir, taskDir, time.Now())
	if _, out := hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil)); out != "" {
		t.Errorf("valid claim blocked: %s", out)
	}
	if code, out := horde(t, "report", "check", taskDir, "--accept"); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestLoopGuardCountResetsWhenTheProblemListChanges(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	tr := execTranscript(t, mainDir)
	blocked := func() bool {
		_, out := hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil))
		return strings.Contains(out, "block")
	}
	blocked()
	blocked() // missing report twice
	writeReport(t, taskDir, map[string]any{"task_id": "T1"})
	for i := 1; i <= 3; i++ { // a different list: three more blocks
		if !blocked() {
			t.Fatalf("block %d after the change", i)
		}
	}
	if blocked() {
		t.Error("4th identical block must give up")
	}
}

// a passing stop resets the loop guard: the next three identical refusals start from zero.
func TestPassingStopResetsTheGuard(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	tr := execTranscript(t, mainDir)
	blocked := func() bool {
		_, out := hookRun(t, "stop", stopEvent(mainDir, tr, claim, nil))
		return strings.Contains(out, "block")
	}
	blocked()
	blocked()
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(mainDir, "a.txt"), old, old)
	validWork(t, mainDir, taskDir, time.Now())
	if blocked() {
		t.Fatal("valid claim blocked")
	}
	os.Remove(filepath.Join(taskDir, "report.json"))
	for i := 1; i <= 3; i++ {
		if !blocked() {
			t.Fatalf("block %d after the reset", i)
		}
	}
	if blocked() {
		t.Error("4th identical block must give up")
	}
}

// an unreadable transcript is not an answer: nothing is cached, and a later readable one still counts.
func TestUnreadableTranscriptIsNotCachedAsNone(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	ev := func(tr string) string { return stopEvent(mainDir, tr, claim, map[string]any{"session_id": "S5"}) }
	if _, out := hookRun(t, "stop", ev("/nonexistent/t.jsonl")); out != "" {
		t.Errorf("%q", out)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "sessions", "S5")); err == nil {
		t.Error("cached an answer for an unreadable transcript")
	}
	if _, out := hookRun(t, "stop", ev(execTranscript(t, mainDir))); !strings.Contains(out, "block") {
		t.Errorf("a later readable transcript must count: %q", out)
	}
}

// no hook code path creates a directory other than .horde/ledger and .horde/sessions.
func TestHooksCreateNoOtherDirectories(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	snapshot := func() string {
		var all []string
		filepath.WalkDir(mainDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			if err == nil && d.IsDir() {
				all = append(all, p)
			}
			return nil
		})
		return strings.Join(all, "\n")
	}
	before := snapshot()
	junk := transcript(t, userLine("Task T1: x. Brief: `/nowhere/at/all/.horde/tasks/T1/brief.md`"), map[string]any{"type": "assistant"})
	hookRun(t, "stop", stopEvent(mainDir, junk, claim, nil))
	hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), claim, map[string]any{"session_id": "S2"}))
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", nil))
	for _, line := range strings.Split(snapshot(), "\n") {
		if !strings.Contains(before, line) && !strings.HasSuffix(line, filepath.Join(".horde", "ledger")) && !strings.HasSuffix(line, filepath.Join(".horde", "sessions")) {
			t.Errorf("unexpected directory %s", line)
		}
	}
}

// --accept also fails when the tree changed after the stop check.
func TestAcceptFailsWhenAFileChangedAfterTheStopCheck(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(mainDir, "a.txt"), old, old)
	validWork(t, mainDir, taskDir, time.Now())
	if _, out := hookRun(t, "stop", stopEvent(mainDir, execTranscript(t, mainDir), claim, nil)); out != "" {
		t.Fatal(out)
	}
	var sc map[string]any
	json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "stop-check.json"))), &sc)
	if sc["tree"] != mainDir {
		t.Errorf("the stop check records the tree it checked: %v", sc["tree"])
	}
	if code, out := horde(t, "report", "check", taskDir, "--accept"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "edited after the stop\n")
	code, out := horde(t, "report", "check", taskDir, "--accept")
	if code != 1 || !strings.Contains(out, "a.txt") || !strings.Contains(out, "claim completion again") {
		t.Errorf("%d %s", code, out)
	}
}

func TestAcceptNotesAMissingTreeAndDoesNotFail(t *testing.T) {
	_, taskDir := testkit.TaskFixture(t)
	writeReport(t, taskDir, goodReport())
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "tree": "/nonexistent/tree", "checked_at": "2020-01-01T00:00:00Z", "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
	code, out := horde(t, "report", "check", taskDir, "--accept")
	if code != 0 || !strings.Contains(out, "note") || !strings.Contains(out, "/nonexistent/tree") {
		t.Errorf("%d %s", code, out)
	}
}

// session-start hook ----------------------------------------------------------

func TestSessionStartHook(t *testing.T) {
	mainDir, worktree := testkit.Repo(t)
	if _, err := initRepo(mainDir); err != nil {
		t.Fatal(err)
	}
	contract := filepath.Join(mainDir, ".horde", "HORDE.md")
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	if err := os.WriteFile(profile, []byte("Docs: none\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCtx := "This repository uses horde, a delegation contract. Read " + contract + " at ticket take-up and before you hand work to another agent or session, and use the `delegate` skill."

	checkEmit := func(t *testing.T, code int, out string) {
		t.Helper()
		if code != 0 {
			t.Fatalf("exit %d, want 0 (out=%q)", code, out)
		}
		var parsed struct {
			HookSpecificOutput struct {
				HookEventName     string `json:"hookEventName"`
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("invalid JSON %q: %v", out, err)
		}
		if parsed.HookSpecificOutput.HookEventName != "SessionStart" {
			t.Errorf("hookEventName = %q, want SessionStart", parsed.HookSpecificOutput.HookEventName)
		}
		if parsed.HookSpecificOutput.AdditionalContext != wantCtx {
			t.Errorf("additionalContext = %q, want %q", parsed.HookSpecificOutput.AdditionalContext, wantCtx)
		}
	}

	t.Run("main checkout", func(t *testing.T) {
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": mainDir}))
		checkEmit(t, code, out)
	})

	t.Run("worktree", func(t *testing.T) {
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": worktree}))
		checkEmit(t, code, out)
	})

	t.Run("empty stdin falls back to cwd", func(t *testing.T) {
		oldWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		defer os.Chdir(oldWD)
		if err := os.Chdir(worktree); err != nil {
			t.Fatal(err)
		}
		code, out := hookRun(t, "session-start", "")
		checkEmit(t, code, out)
	})

	t.Run("invalid non-empty JSON is silent", func(t *testing.T) {
		code, out := hookRun(t, "session-start", "{bad json")
		if code != 0 || out != "" {
			t.Errorf("got (%d, %q), want (0, \"\")", code, out)
		}
	})

	t.Run("outside horde repo is silent", func(t *testing.T) {
		nonHorde, _ := testkit.Repo(t)
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": nonHorde}))
		if code != 0 || out != "" {
			t.Errorf("got (%d, %q), want (0, \"\")", code, out)
		}
	})

	t.Run("missing HORDE.md is silent", func(t *testing.T) {
		dir, _ := testkit.Repo(t)
		if err := os.MkdirAll(filepath.Join(dir, ".horde"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": dir}))
		if code != 0 || out != "" {
			t.Errorf("got (%d, %q), want (0, \"\")", code, out)
		}
	})

	setProfile := func(t *testing.T, body string) {
		t.Helper()
		if err := os.WriteFile(profile, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.WriteFile(profile, []byte("Docs: none\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
	sentence := func(keys string) string {
		return " Its .horde/profile.md still has TODO: " + keys + " — fill each or set none (delegate skill, step 1)."
	}

	for _, c := range []struct{ name, body, keys string }{
		{"TODO keys are named", "# Profile\nDocs: TODO ignored\n<!-- Lint: TODO -->\n<!--\nOpen dirs: TODO\n-->\n## Smoke: TODO\nBeck: TODO (default: off)\nCode dirs: TODO\nShip command (x; y): TODO, or \"none\"\nTests: go test\nBeck: TODO again\n", "Docs, Beck, Code dirs, Ship command"},
		{"colon inside parentheses", "Ship command (x: y): TODO\n", "Ship command"},
		{"complete comment before key", "<!-- x --> Docs: TODO\nLint: none <!-- Tests: TODO -->\n", "Docs"},
		{"unclosed comment drops the rest", "Docs: none <!-- Lint: TODO\nTests: TODO\n-->\nSetup: TODO\n", "Setup"},
		{"fenced block skipped", "```\nDocs: TODO\n```\nLint: TODO\n", "Lint"},
		{"unclosed fence is ignored", "Docs: TODO\n```\nLint: TODO\n", "Docs, Lint"},
		{"nested parentheses in key", "Ship command (x (y)): TODO\n", "Ship command"},
		{"TODO must be a word", "Docs: TODOLIST x\nLint: TODO, or none\nTests: TODO\nSetup: TODO(x)\n", "Lint, Tests, Setup"},
		{"bullets and bold are not keys", "- Docs: TODO\n**Lint**: TODO\n* Tests: TODO\nSetup: TODO\n", "Setup"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setProfile(t, c.body)
			code, out := hookRun(t, "session-start", event(map[string]any{"cwd": mainDir}))
			want := wantCtx + sentence(c.keys)
			var parsed struct {
				HookSpecificOutput struct {
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(out), &parsed); err != nil || code != 0 {
				t.Fatalf("(%d, %q): %v", code, out, err)
			}
			if got := parsed.HookSpecificOutput.AdditionalContext; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}

	t.Run("filled profile with headings and comments gives the plain context", func(t *testing.T) {
		setProfile(t, "# Profile\n## Smoke: TODO\n<!-- Docs: TODO -->\n<!--\nLint: TODO\n-->\nDocs: none\n")
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": mainDir}))
		checkEmit(t, code, out)
	})

	t.Run("missing profile gives the plain context", func(t *testing.T) {
		setProfile(t, "x\n")
		if err := os.Remove(profile); err != nil {
			t.Fatal(err)
		}
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": mainDir}))
		checkEmit(t, code, out)
	})

	t.Run("HORDE_WORKER set is silent", func(t *testing.T) {
		t.Setenv("HORDE_WORKER", "1")
		code, out := hookRun(t, "session-start", event(map[string]any{"cwd": mainDir}))
		if code != 0 || out != "" {
			t.Errorf("got (%d, %q), want (0, \"\")", code, out)
		}
	})
}
