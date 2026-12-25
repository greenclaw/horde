package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func hookRun(t *testing.T, name, input string) (int, string) {
	t.Helper()
	old := stdin
	stdin = strings.NewReader(input)
	defer func() { stdin = old }()
	return horde(t, "hook", name)
}

func bashEvent(mainDir, name string, extra map[string]any) string {
	m := map[string]any{"session_id": "S1", "cwd": mainDir, "hook_event_name": name, "tool_name": "Bash",
		"tool_input": map[string]any{"command": "go test ./..."}}
	for k, v := range extra {
		m[k] = v
	}
	return testkit.Event(m)
}

// never fails, never prints.
func TestHooksNeverFailAndNeverPrint(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	bare := t.TempDir()
	for _, name := range []string{"post-tool", "stop"} {
		for label, in := range map[string]string{
			"empty": "", "garbage": "{{{", "array": "[1]", "no cwd": `{"session_id":"s"}`,
			"no repository": testkit.Event(map[string]any{"session_id": "s", "cwd": bare, "tool_name": "Bash", "hook_event_name": "Stop"}),
			"missing cwd":   testkit.Event(map[string]any{"session_id": "s", "cwd": "/nonexistent/x", "tool_name": "Bash"}),
			"wrong types":   `{"session_id":5,"cwd":[],"tool_input":"x","tool_response":3,"last_assistant_message":{}}`,
			"unwritable": testkit.Event(map[string]any{"session_id": "s", "cwd": mainDir, "tool_name": "Bash", "hook_event_name": "PostToolUse",
				"tool_input": map[string]any{"command": "x"}, "last_assistant_message": "report.json"}),
		} {
			if code, out := hookRun(t, name, in); code != 0 || out != "" {
				t.Errorf("%s/%s: exit %d output %q", name, label, code, out)
			}
		}
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("boom") }

func TestHooksRecoverFromPanics(t *testing.T) {
	old := stdin
	stdin = panicReader{}
	defer func() { stdin = old }()
	for _, name := range []string{"post-tool", "stop"} {
		if code, out := horde(t, "hook", name); code != 0 || out != "" {
			t.Errorf("%s: %d %q", name, code, out)
		}
	}
}

// eventsSeen is how many events the hooks kept in dir's .horde/debug-events, made here: proof that the hook ran there.
func eventsSeen(t *testing.T, dir string) int {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(dir, ".horde", "debug-events"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func debugEvents(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".horde", "debug-events"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestHordeWorkerDisablesHooks(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	debugEvents(t, mainDir)
	t.Setenv("HORDE_WORKER", "1")
	hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", nil))
	if eventsSeen(t, mainDir) != 0 {
		t.Error("HORDE_WORKER must make the hook do nothing")
	}
}

func TestNoHordeDirectoryMeansSilence(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	if code, out := hookRun(t, "post-tool", bashEvent(mainDir, "PostToolUse", nil)); code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde")); err == nil {
		t.Error("the hook must not create .horde/")
	}
}

// The post-tool hook starts no subprocess: with an empty PATH any git call would fail.
func TestPostToolStartsNoSubprocess(t *testing.T) {
	mainDir, wt := testkit.Repo(t)
	debugEvents(t, mainDir)
	// a worktree whose .git file holds a relative path, as `git worktree add --relative-paths` writes
	rel, err := filepath.Rel(wt, filepath.Join(mainDir, ".git", "worktrees", "wt"))
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(wt, ".git"), "gitdir: "+rel+"\n")
	if !strings.HasPrefix(rel, "..") {
		t.Fatalf("gitdir not relative: %s", rel)
	}
	sub := filepath.Join(wt, "sub", "dir")
	os.MkdirAll(sub, 0o755)
	t.Setenv("PATH", "")
	for i, cwd := range []string{mainDir, filepath.Join(mainDir, "x"), wt, sub} {
		os.MkdirAll(cwd, 0o755)
		code, out := hookRun(t, "post-tool", bashEvent(cwd, "PostToolUse", nil))
		if code != 0 || out != "" {
			t.Fatalf("%s: %d %q", cwd, code, out)
		}
		if n := eventsSeen(t, mainDir); n != i+1 {
			t.Errorf("%s: %d events, want %d", cwd, n, i+1)
		}
	}
}

func TestSubmoduleCheckoutIsItsOwnMain(t *testing.T) {
	root := t.TempDir()
	debugEvents(t, filepath.Join(root, "sub"))
	os.MkdirAll(filepath.Join(root, "modules", "sub"), 0o755)
	testkit.Write(t, filepath.Join(root, "sub", ".git"), "gitdir: ../modules/sub\n")
	hookRun(t, "post-tool", bashEvent(filepath.Join(root, "sub"), "PostToolUse", nil))
	if eventsSeen(t, filepath.Join(root, "sub")) != 1 {
		t.Error("the event of a submodule belongs to its own .horde")
	}
}
