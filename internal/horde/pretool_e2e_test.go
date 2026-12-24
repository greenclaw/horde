package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// The executor guard through the real binary, on an untouched horde init profile and on one that lists a type.
func TestPreToolGuardEndToEnd(t *testing.T) {
	mainDir, _ := testkit.Repo(t)
	c := &cycle{t: t, main: mainDir, tree: mainDir, session: "S1", id: "T1"}
	c.setup()
	brief := filepath.Join(c.taskDir, "brief.md")
	filled := testkit.Read(t, brief) // the template's stage owners still offer alternatives: keep the first of each
	for _, stage := range []string{"Plan critique:", "Fact-check:", "Package review:", "Live smoke:"} {
		_, rest, _ := strings.Cut(filled, "\n"+stage)
		line, _, _ := strings.Cut(rest, "\n")
		first, _, ok := strings.Cut(line, " | ")
		if !ok {
			t.Fatalf("no alternatives on %s %q", stage, line)
		}
		filled = strings.Replace(filled, stage+line, stage+first, 1)
	}
	gitLog := filepath.Join(t.TempDir(), "git.log")
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "git"), "#!/bin/sh\necho \"$@\" >> '"+gitLog+"'\nexit 1\n")
	testkit.Binary(t) // built with the real git
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	call := func(input map[string]any) result {
		t.Helper()
		r := run2(t, testkit.Event(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Agent", "session_id": "S1", "cwd": mainDir, "tool_input": input}), "hook", "pre-tool")
		if r.code != 0 {
			t.Fatalf("exit %d: %s%s", r.code, r.out, r.errOut)
		}
		return r
	}
	denied := func(r result, want string) {
		t.Helper()
		if !strings.Contains(r.out, `"permissionDecision":"deny"`) || !strings.Contains(r.out, want) {
			t.Errorf("not denied with %q: %q %q", want, r.out, r.errOut)
		}
	}
	passed := func(r result) {
		t.Helper()
		if r.out != "" || r.errOut != "" {
			t.Errorf("not passed in silence: %q %q", r.out, r.errOut)
		}
	}
	line := "Task T1: implement. Brief: " + brief
	denied(call(map[string]any{"prompt": line, "model": "sonnet"}), "alternatives for Plan critique")
	testkit.Write(t, brief, filled)
	denied(call(map[string]any{"prompt": line}), "model")
	passed(call(map[string]any{"prompt": line, "model": "sonnet"}))
	passed(call(map[string]any{"subagent_type": "Explore", "prompt": "find the parser"}))

	profile := filepath.Join(mainDir, ".horde", "profile.md")
	text := testkit.Read(t, profile)
	listed := strings.Replace(text, "needs a brief): none", "needs a brief): implementer", 1)
	if listed == text {
		t.Fatalf("no Executor agent types line to change:\n%s", text)
	}
	testkit.Write(t, profile, listed)
	denied(call(map[string]any{"subagent_type": "implementer", "prompt": line}), "model")
	denied(call(map[string]any{"subagent_type": "implementer", "prompt": "go", "model": "sonnet"}), "names no brief")
	passed(call(map[string]any{"subagent_type": "implementer", "prompt": line, "model": "sonnet"}))
	passed(call(map[string]any{"subagent_type": "Explore", "prompt": "find the parser"}))
	if data, err := os.ReadFile(gitLog); err == nil {
		t.Errorf("git was run: %s", data)
	}

	// what the hook cannot judge passes, with one line on stderr
	noted := func(r result) {
		t.Helper()
		if r.code != 0 || r.out != "" || strings.Count(r.errOut, "\n") != 1 || !strings.Contains(r.errOut, "pre-tool") {
			t.Errorf("want a pass with one stderr line: %d %q %q", r.code, r.out, r.errOut)
		}
	}
	noted(run2(t, "{not json", "hook", "pre-tool"))
	noted(call(nil))
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	noted(call(map[string]any{"prompt": line}))
}
