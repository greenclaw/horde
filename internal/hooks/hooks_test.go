package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/feedback"
	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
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
	wrap := `<teammate-message teammate_id="team-lead" summary="Fix hooks for real events">` + "\n"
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
		{"launch line followed by continuation text", []any{testkit.UserLine(launch + "\n\nThe task goes on; a message from the lead:\n\nFix round 1")}, true},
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

func readStopCheck(t *testing.T, taskDir string) (sc report.StopCheck, ok bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(taskDir, "stop-check.json"))
	if err != nil {
		return sc, false
	}
	if err := json.Unmarshal(data, &sc); err != nil {
		t.Fatal(err)
	}
	return sc, true
}

func TestStopGaveUpRecordsTreeAndSession(t *testing.T) {
	t.Run("worktree root and subdir", func(t *testing.T) {
		for _, sub := range []string{"", filepath.Join("nested", "dir")} {
			name := "root"
			if sub != "" {
				name = "subdir"
			}
			t.Run(name, func(t *testing.T) {
				testkit.FbHome(t)
				mainDir, taskDir := testkit.TaskFixture(t)
				wt := filepath.Join(filepath.Dir(mainDir), "wt")
				cwd := wt
				if sub != "" {
					cwd = filepath.Join(wt, sub)
					if err := os.MkdirAll(cwd, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				tr := testkit.ExecTranscript(t, mainDir)
				ev := testkit.StopEvent(mainDir, tr, testkit.Claim, map[string]any{"cwd": cwd, "session_id": "S-giveup"})
				for i := 0; i < maxBlocks; i++ {
					_, out := hookRun(t, "stop", ev)
					if !strings.Contains(out, `"decision":"block"`) {
						t.Fatalf("attempt %d: want block, got %q", i+1, out)
					}
				}
				_, out := hookRun(t, "stop", ev)
				if out != "" {
					t.Fatalf("give-up stop must pass through, got %q", out)
				}
				sc, ok := readStopCheck(t, taskDir)
				if !ok {
					t.Fatal("stop-check.json not written on give-up")
				}
				if sc.OK || !sc.GaveUp || sc.Head != "" || sc.Session != "S-giveup" || len(sc.Problems) == 0 {
					t.Fatalf("unexpected give-up stop-check: %+v", sc)
				}
				if !filepath.IsAbs(sc.Tree) || !repo.SamePath(sc.Tree, wt) {
					t.Fatalf("stop-check.json tree = %q, want worktree root %q", sc.Tree, wt)
				}
				// --accept must keep refusing a given-up stop check even when tree is recorded.
				if _, probs := report.AcceptCheck(taskDir); len(probs) == 0 || !strings.Contains(probs[0], "gave up") {
					t.Fatalf("AcceptCheck should still refuse give-up: %v", probs)
				}
			})
		}
	})

	t.Run("cwd inside git dir leaves tree empty", func(t *testing.T) {
		testkit.FbHome(t)
		mainDir, taskDir := testkit.TaskFixture(t)
		gitSub := filepath.Join(mainDir, ".git", "worktrees", "wt")
		if _, err := os.Stat(gitSub); err != nil {
			t.Fatal(err)
		}
		tr := testkit.ExecTranscript(t, mainDir)
		ev := testkit.StopEvent(mainDir, tr, testkit.Claim, map[string]any{"cwd": gitSub, "session_id": "S-gitdir"})
		for i := 0; i <= maxBlocks; i++ {
			hookRun(t, "stop", ev)
		}
		sc, ok := readStopCheck(t, taskDir)
		if !ok || !sc.GaveUp {
			t.Fatalf("expected give-up stop-check, got ok=%v sc=%+v", ok, sc)
		}
		if sc.Tree != "" {
			t.Fatalf("stop-check.json tree = %q, want empty when cwd is inside .git", sc.Tree)
		}
	})
}

func TestLaunchTaskPathWithSpace(t *testing.T) {
	parent := t.TempDir()
	mainDir := filepath.Join(parent, "my repo")
	otherDir := filepath.Join(parent, "other")
	taskDir := filepath.Join(mainDir, ".horde", "tasks", "T1")
	task2Dir := filepath.Join(mainDir, ".horde", "tasks", "T2")
	otherTaskDir := filepath.Join(otherDir, ".horde", "tasks", "T1")
	for _, d := range []string{taskDir, task2Dir, otherTaskDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(d, "brief.md"), "# Task "+filepath.Base(d)+"\n")
	}
	brief := filepath.Join(taskDir, "brief.md")
	brief2 := filepath.Join(task2Dir, "brief.md")
	otherBrief := filepath.Join(otherTaskDir, "brief.md")
	t.Setenv("HOME", parent)
	tilde := "~/my repo/.horde/tasks/T1/brief.md"

	cases := []struct {
		name string
		text string
		want bool
	}{
		{"space in path", "Task T1: implement. Brief: " + brief, true},
		{"space in markdown link", "Task T1: implement. Brief: [x](" + brief + ")", true},
		{"newline in link text", "Task T1: implement. Brief: [the\nbrief](" + brief + ")", true},
		{"Brief: in link text", "Task T1: implement. Brief: [Brief: T1](" + brief + ")", true},
		{"Brief: in link text then second Brief:", "Task T1: implement. Brief: [Brief: T1](/docs/a.md) Brief: " + brief, true},
		{"space in quoted path", `Task T1: implement. Brief: "` + brief + `"`, true},
		{"space in brackets", "Task T1: implement. Brief: [" + brief + "]", true},
		{"space in underscore emphasis", "Task T1: implement. Brief: _" + brief + "_", true},
		{"space in tilde path", "Task T1: implement. Brief: " + tilde, true},
		{"angle-bracketed relative path", "Task T1: implement. Brief: <.horde/tasks/T1/brief.md>", true},
		{"angle-bracketed tilde path", "Task T1: implement. Brief: <" + tilde + ">", true},
		{"sentence with slash before relative path", "Task T1: implement. Brief: read docs/a.md, then .horde/tasks/T1/brief.md", false},
		{"newline after Brief:", "Task T1: implement. Brief:\n" + brief, true},
		{"newline inside path after Brief:", "Task T1: implement. Brief: /docs/a.md\n" + brief, false},
		{"two Brief: labels on one line", "Task T1: implement. Brief: /docs/a.md Brief: " + brief, true},
		{"other repo T1 then main T1 stops at first match", "Task T1: implement. Brief: " + otherBrief + "\nBrief: " + brief, false},
		{"spaced bogus path then main T1 line", "Task T1: implement. Brief: /docs/a.md, context " + otherBrief + "\nBrief: " + brief, true},
		{"parens in bogus path then main T1 line", "Task T1: implement. Brief: /src/app(old)/.horde/tasks/T1/brief.md\nBrief: " + brief, true},
		{"T2 and T1 same line then main T1 line", "Task T1: implement. Brief: " + brief2 + " Context: " + brief + "\nBrief: " + brief, true},
		{"two briefs T2 then T1 same line", "Task T1: implement. Brief: " + brief2 + " Context: " + brief, false},
		{"two briefs T2 line then T1 line", "Task T1: implement. Brief: " + brief2 + "\nBrief: " + brief, true},
		{"two briefs T1 then T2", "Task T1: implement. Brief: " + brief + "\nBrief: " + brief2, true},
	}
	for _, c := range cases {
		got, ok := launchTask(c.text, mainDir)
		if ok != c.want || (ok && got != taskDir) {
			t.Errorf("%s: got (%q, %v), want ok=%v", c.name, got, ok, c.want)
		}
	}
}

func TestStopNothingCommittedOriginPrefixBase(t *testing.T) {
	testkit.FbHome(t)
	mainDir, taskDir := testkit.TaskFixture(t)
	wt := filepath.Join(filepath.Dir(mainDir), "wt")
	base := testkit.Git(t, wt, "rev-parse", "HEAD")

	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, mainDir, "init", "--bare", "-q", "-b", "main", origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", origin)
	testkit.Git(t, mainDir, "commit", "-q", "--allow-empty", "-m", "main moved")
	testkit.Git(t, mainDir, "push", "-q", "origin", "main")
	testkit.Git(t, wt, "merge", "-q", "--ff-only", "origin/main")
	testkit.Write(t, filepath.Join(wt, "new.go"), "package p\n")

	brief := filepath.Join(taskDir, "brief.md")
	testkit.Write(t, brief, "# Task T1: test\nBase: origin/main @ "+base[:7]+"\n## Run config\nMode: session\nMethodology: dev\n")
	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"task_id": "T1", "status": "success", "summary": "done",
 "decisions_made": [], "deviations": [], "shared_file_requests": [], "residual_risk": [], "lessons": []}`)

	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, map[string]any{"cwd": wt}))
	if !strings.Contains(out, "nothing committed") {
		t.Fatalf("stop hook allowed fast-forwarded origin/main claim with uncommitted work: got %q", out)
	}
}

func TestStopCheckDirtyOnGitStatusStderrWarning(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read chmod 000 directories")
	}
	testkit.FbHome(t)
	mainDir, taskDir := testkit.TaskFixture(t)
	wt := filepath.Join(filepath.Dir(mainDir), "wt")
	testkit.Git(t, wt, "commit", "-q", "--allow-empty", "-m", "work")

	unreadable := filepath.Join(wt, "unreadable")
	if err := os.Mkdir(unreadable, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o755) })

	testkit.Write(t, filepath.Join(taskDir, "report.json"), `{"task_id": "T1", "status": "success", "summary": "done",
 "decisions_made": [], "deviations": [], "shared_file_requests": [], "residual_risk": [], "lessons": []}`)
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, map[string]any{"cwd": wt}))
	if out != "" {
		t.Fatalf("expected stop hook to pass and record dirty=true, got block: %s", out)
	}
	sc, ok := readStopCheck(t, taskDir)
	if !ok {
		t.Fatal("stop-check.json not written")
	}
	if !sc.Dirty {
		t.Fatalf("stop-check recorded dirty=false despite git status warning on stderr: %+v", sc)
	}
}

func TestStopNothingCommittedIgnoresBaseOutsideHeader(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	wt := filepath.Join(filepath.Dir(mainDir), "wt")
	head := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(wt, "new.go"), "package p\n")
	testkit.Write(t, filepath.Join(taskDir, "brief.md"), "# Task T1: test\n\n## Run config\nMode: session\nMethodology: dev\n\n## Context\nPrevious: Base: main @ "+head[:7]+"\n")

	if probs := nothingCommitted(taskDir, wt, head); len(probs) != 0 {
		t.Fatalf("nothingCommitted read Base sha from body instead of header: %v", probs)
	}
}
