package hooks

import (
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/feedback"
	"horde/internal/testkit"
)

// hookRun runs one hook event as `horde hook <name>` does, with input on stdin.
func hookRun(t *testing.T, name, input string) (int, string) {
	t.Helper()
	var out strings.Builder
	code := RunHook(name, strings.NewReader(input), &out)
	return code, out.String()
}

func TestExecutorDetection(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	launch := testkit.LaunchText(mainDir, "T1")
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
		{"launch form", []any{testkit.UserLine(launch)}, true},
		{"with envelope", []any{testkit.UserLine("[agent-deck from:d45-1795]\n" + launch)}, true},
		{"envelope and spaces", []any{testkit.UserLine("  [agent-deck from:x] \n\n " + launch)}, true},
		{"teammate wrapper", []any{testkit.UserLine(wrap + launch + "\nRead the brief.\n</teammate-message>")}, true},
		{"teammate wrapper, spaces and envelope", []any{testkit.UserLine("  [agent-deck from:x]\n" + wrap + "\n " + launch)}, true},
		{"envelope inside the wrapper", []any{testkit.UserLine(wrap + "[agent-deck from:x] " + launch)}, true},
		{"teammate-wrapped reviewer prompt", []any{testkit.UserLine(wrap + "Fresh package review. Brief (the spec): " + filepath.Join(taskDir, "brief.md") + "\n</teammate-message>")}, false},
		{"block list content", []any{testkit.UserLine(blocks)}, true},
		{"lines before the first user message", append(pre, testkit.UserLine(launch)), true},
		{"meta user lines are skipped", []any{meta, testkit.UserLine(launch)}, true},
		{"backticked path", []any{testkit.UserLine("Task T1: x. Brief: `" + filepath.Join(taskDir, "brief.md") + "`")}, true},
		{"bold path", []any{testkit.UserLine("Task T1: x. Brief: **" + filepath.Join(taskDir, "brief.md") + "**")}, true},
		{"quoted path", []any{testkit.UserLine(`Task T1: x. Brief: "` + filepath.Join(taskDir, "brief.md") + `".`)}, true},
		{"markdown link", []any{testkit.UserLine("Task T1: x. Brief: [brief](" + filepath.Join(taskDir, "brief.md") + ")")}, true},
		{"tilde path", []any{testkit.UserLine(tilde)}, true},
		{"relative path is resolved against the main checkout", []any{testkit.UserLine(rel)}, true},
		{"relative path with ./", []any{testkit.UserLine("Task T1: x. Brief: ./.horde/tasks/T1/brief.md")}, true},
		{"brief that does not exist", []any{testkit.UserLine("Task T9: x. Brief: " + filepath.Join(mainDir, ".horde", "tasks", "T9", "brief.md"))}, false},
		{"reviewer prompt naming the brief", []any{testkit.UserLine(reviewer)}, false},
		{"task and brief ids differ", []any{testkit.UserLine(mismatch)}, false},
		{"launch text in a later message only", []any{testkit.UserLine("hello"), testkit.UserLine(launch)}, false},
		{"no user message", []any{map[string]any{"type": "assistant"}}, false},
		{"launch form not at the start", []any{testkit.UserLine("Please. " + launch)}, false},
	}
	for _, c := range cases {
		got, ok := executorTask(testkit.Transcript(t, c.lines...), mainDir)
		if ok != c.want || (ok && got != taskDir) {
			t.Errorf("%s: got (%q, %v), want executor=%v", c.name, got, ok, c.want)
		}
	}
	if _, ok := executorTask("/nonexistent", mainDir); ok {
		t.Error("an unreadable transcript is not an executor")
	}
}

// Round 2, item 3 and 4.
func TestWrapperAttributeMayContainGreaterThan(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	text := `<teammate-message teammate_id="x" summary="a > b">` + "\n" + testkit.LaunchText(mainDir, "T1") + "\n</teammate-message>"
	if got, ok := executorTask(testkit.Transcript(t, testkit.UserLine(text)), mainDir); !ok || got != taskDir {
		t.Errorf("%q %v", got, ok)
	}
}

func TestStopGaveUpIsRecordedOnce(t *testing.T) {
	dir := testkit.FbHome(t)
	mainDir, _ := testkit.TaskFixture(t)
	tr := testkit.ExecTranscript(t, mainDir)
	gave := func() (n int) {
		for _, r := range testkit.FbRows[feedback.FeedbackRow](t, dir) {
			if strings.HasSuffix(r.Text, "gave up after three identical refusals") {
				n++
			}
		}
		return
	}
	for i := 1; i <= maxBlocks; i++ { // three real refusals, one row each
		hookRun(t, "stop", testkit.StopEvent(mainDir, tr, testkit.Claim, nil))
		if n := len(testkit.FbRows[feedback.FeedbackRow](t, dir)); n != i {
			t.Fatalf("after refusal %d: %d rows", i, n)
		}
	}
	hookRun(t, "stop", testkit.StopEvent(mainDir, tr, testkit.Claim, nil)) // the stop that gives up
	if n := len(testkit.FbRows[feedback.FeedbackRow](t, dir)); n != maxBlocks+1 || gave() != 1 {
		t.Fatalf("%d rows, %d give-up rows", n, gave())
	}
	hookRun(t, "stop", testkit.StopEvent(mainDir, tr, testkit.Claim, nil)) // later stops with the same problems record nothing
	hookRun(t, "stop", testkit.StopEvent(mainDir, tr, testkit.Claim, nil))
	if n := len(testkit.FbRows[feedback.FeedbackRow](t, dir)); n != maxBlocks+1 || gave() != 1 {
		t.Fatalf("later stops: %d rows, %d give-up rows", n, gave())
	}
}
