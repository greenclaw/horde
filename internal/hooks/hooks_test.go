package hooks

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// stopRig is an executor worktree of TaskFixture: a brief with Base (the worktree's HEAD) and mode, a report listing
// changed, and a ledger row of a passing go test run in that tree after every change.
func stopRig(t *testing.T, mode string, changed ...any) (mainDir, wt, taskDir, base string) {
	t.Helper()
	mainDir, taskDir = testkit.TaskFixture(t)
	wt = filepath.Join(filepath.Dir(mainDir), "wt")
	base = testkit.Git(t, wt, "rev-parse", "HEAD")
	brief := filepath.Join(taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "\n", "\nBase: main @ "+base[:7]+"\nMode: "+mode+"\n", 1))
	r := map[string]any{
		"task_id": "T1", "status": "success", "summary": "done",
		"stages": []any{
			map[string]any{"name": "spec_vs_code_check", "status": "done", "evidence": "read"},
			map[string]any{"name": "implement", "status": "done"},
			map[string]any{"name": "checks", "status": "done"},
		},
		"done_when": []any{
			map[string]any{"check": "go test ./...", "kind": "command", "result": "pass", "evidence": ""},
			map[string]any{"check": "the thing works", "kind": "behaviour", "result": "pass", "evidence": "saw it"},
			map[string]any{"check": "none", "kind": "behaviour", "result": "pass", "evidence": "no smoke"},
		},
		"changed_files": append([]any{}, changed...), "decisions_made": []any{}, "deviations": []any{}, "shared_file_requests": []any{},
		"residual_risk": []any{}, "reading_list": []any{}, "lessons": []any{},
	}
	testkit.Write(t, filepath.Join(taskDir, "report.json"), testkit.JsonLine(t, r))
	return mainDir, wt, taskDir, base
}

// stopIn writes the passing ledger row (dated after every file of the tree) and claims from wt.
func stopIn(t *testing.T, mainDir, wt string) string {
	t.Helper()
	ledger := filepath.Join(mainDir, ".horde", "ledger")
	if err := os.MkdirAll(ledger, 0o755); err != nil {
		t.Fatal(err)
	}
	row := map[string]any{"ts": time.Now().Add(time.Second).Format(time.RFC3339Nano), "agent": "", "ok": true, "cmd": "go test ./...", "tree": wt}
	testkit.Write(t, filepath.Join(ledger, "S1.jsonl"), testkit.JsonLine(t, row))
	_, out := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, map[string]any{"cwd": wt}))
	return out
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

func TestStopDirtyCountsUntrackedNotIgnored(t *testing.T) {
	for name, c := range map[string]struct {
		file  string
		dirty bool
	}{
		"untracked new file": {"scratch.txt", true},
		"ignored file":       {"build.log", false},
	} {
		t.Run(name, func(t *testing.T) {
			mainDir, wt, taskDir, _ := stopRig(t, "session", "new.go")
			testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), "*.log\n")
			testkit.Write(t, filepath.Join(wt, "new.go"), "package x\n")
			testkit.Git(t, wt, "add", "new.go")
			testkit.Git(t, wt, "commit", "-q", "-m", "work")
			testkit.Write(t, filepath.Join(wt, c.file), "x\n")
			if out := stopIn(t, mainDir, wt); out != "" {
				t.Fatalf("refused: %s", out)
			}
			if sc, ok := readStopCheck(t, taskDir); !ok || !sc.OK || sc.Dirty != c.dirty {
				t.Fatalf("stop-check %+v, want ok and dirty=%v", sc, c.dirty)
			}
		})
	}
}

func TestStopRefusesNothingCommitted(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		changed []any
		refused bool
	}{
		{"session, head at Base, changed files listed", "session", []any{"new.go"}, true},
		{"session, fast-forwarded onto a newer Base branch, changed files listed", "session", []any{"new.go"}, true},
		{"session, head at Base, no changed files", "session", nil, false},
		{"subagent, head at Base, changed files listed", "subagent", []any{"new.go"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mainDir, wt, taskDir, base := stopRig(t, c.mode, c.changed...)
			if strings.HasPrefix(c.name, "session, fast-forwarded") { // main moved on; the executor merged it, committing nothing
				testkit.Git(t, mainDir, "commit", "-q", "--allow-empty", "-m", "main moved")
				testkit.Git(t, wt, "merge", "-q", "--ff-only", "main")
			}
			if len(c.changed) > 0 {
				testkit.Write(t, filepath.Join(wt, "new.go"), "package x\n") // left untracked
			}
			out := stopIn(t, mainDir, wt)
			sc, written := readStopCheck(t, taskDir)
			if !c.refused {
				if out != "" || !written || !sc.OK {
					t.Fatalf("want accepted: %q %+v", out, sc)
				}
				return
			}
			if !strings.Contains(out, "nothing committed: head "+testkit.Git(t, wt, "rev-parse", "--short=7", "HEAD")+" has no commit beyond Base "+base[:7]) || !strings.Contains(out, "move scratch files to "+taskDir) {
				t.Fatalf("want the nothing-committed refusal: %s", out)
			}
			if strings.Contains(out, "missing or invalid") || strings.Contains(out, "horde report new") {
				t.Errorf("the refusal must not send the executor back to the report: %s", out)
			}
			if written && sc.OK {
				t.Fatalf("stop-check.json written as accepted: %+v", sc)
			}
		})
	}
}

// Entries under the main checkout's .horde/ are never committed, so they ask for no commit (t:#308).
func TestNothingCommittedIgnoresHordeFiles(t *testing.T) {
	mainDir, wt, taskDir, base := stopRig(t, "session")
	abs := filepath.Join(mainDir, ".horde", "tasks", "T1", "probe.py")
	link := filepath.Join(t.TempDir(), "main")
	if err := os.Symlink(mainDir, link); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		changed []any
		refused bool
	}{
		"relative":                   {[]any{".horde/tasks/T1/probe.py", "./.horde/x (log)"}, false},
		"absolute":                   {[]any{abs}, false},
		"beside a product file":      {[]any{abs, "new.go"}, true},
		"leaves .horde":              {[]any{".horde/../new.go"}, true},
		"absolute outside":           {[]any{filepath.Join(wt, "new.go")}, true},
		"a name that only starts so": {[]any{".horde-notes.md"}, true},
		"not a string":               {[]any{map[string]any{"path": ".horde/x"}}, true},
		"two files in one string":    {[]any{".horde/x.py, new.go"}, true},
		"two files, a space":         {[]any{".horde/x.py new.go"}, true},
		"two files, notes":           {[]any{".horde/x.py (log), new.go (code)"}, true},
		"gone, by a symlinked main":  {[]any{filepath.Join(link, ".horde", "gone", "x"), filepath.Join(link, ".horde", "x (log)")}, false},
	} {
		testkit.Write(t, filepath.Join(taskDir, "report.json"), testkit.JsonLine(t, map[string]any{"changed_files": c.changed}))
		if got := nothingCommitted(taskDir, wt, base); (len(got) > 0) != c.refused {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The whole stop check accepts a claim on Base whose only changed file lies under .horde/.
func TestStopAcceptsHordeOnlyChangesAtBase(t *testing.T) {
	mainDir, wt, taskDir, _ := stopRig(t, "session", ".horde/tasks/T1/probe.py")
	testkit.Write(t, filepath.Join(taskDir, "probe.py"), "x\n")
	out := stopIn(t, mainDir, wt)
	if sc, ok := readStopCheck(t, taskDir); out != "" || !ok || !sc.OK {
		t.Fatalf("want accepted: %q", out)
	}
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
				if _, probs := report.AcceptCheck(taskDir, io.Discard, true); len(probs) == 0 || !strings.Contains(probs[0], "gave up") {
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
