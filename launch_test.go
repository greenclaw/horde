package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const launchBrief = `# Task T1: x

## Run config
Mode: session
Methodology: dev
Model: sonnet          Effort: medium

## Stage owners
Implement: executor

## Done when
- Behaviour: it works
`

// launchRepo is a main checkout with .horde/tasks/T1/brief.md; the brief is edited by the caller's replacements.
func launchRepo(t *testing.T, replace ...string) (f *beckFake, main, task string) {
	t.Helper()
	f = newBeckFake(t)
	main = beckRepo(t, beckOn)
	task = filepath.Join(main, ".horde", "tasks", "T1")
	if err := os.MkdirAll(task, 0o755); err != nil {
		t.Fatal(err)
	}
	brief := launchBrief
	for i := 0; i+1 < len(replace); i += 2 {
		if !strings.Contains(brief, replace[i]) {
			t.Fatalf("brief has no %q", replace[i])
		}
		brief = strings.Replace(brief, replace[i], replace[i+1], 1)
	}
	write(t, filepath.Join(task, "brief.md"), brief)
	write(t, filepath.Join(f.dir, "current.json"), `{"id":"beck-1","group":"g"}`)
	return f, main, task
}

func TestLaunchArgv(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		model string
		wrap  string
		eff   string
	}{
		{"claude takes model and effort from the brief", []string{"--harness", "claude"}, "sonnet", "ctx-500k", "medium"},
		{"claude flags win", []string{"--harness=claude", "--model", "haiku", "--effort", "low"}, "haiku", "ctx-500k", "low"},
		{"kimi", []string{"--harness", "kimi"}, "k3-256k", "kimi-k3-env", "medium"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, main, task := launchRepo(t)
			var out, errb bytes.Buffer
			if code := run(append([]string{"launch", task}, c.args...), &out, &errb); code != 0 {
				t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
			}
			want := []string{"launch", "-c", "claude", "-t", "T1", "-w", "task/T1", "-location", "subdirectory",
				"-message-file", filepath.Join(task, "launch.txt"), "-wrapper", filepath.Join(f.home, ".local", "bin", c.wrap) + " {command}",
				"-model", c.model, "-effort", c.eff, "-json", main}
			calls := f.changes()
			if len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
				t.Errorf("calls = %q\nwant %q", calls, want)
			}
			if got, want := read(t, filepath.Join(task, "launch.txt")), "Task T1: implement. Brief: "+filepath.Join(task, "brief.md")+"\n"; got != want {
				t.Errorf("launch.txt = %q, want %q", got, want)
			}
		})
	}
}

func TestLaunchTimeoutNamesWhatMayRemain(t *testing.T) {
	for _, c := range []struct{ hang, branch string }{
		{"1", "feature/task/T1 or task/T1"}, // nothing printed before the kill: both names agent-deck may give
		{"json", "prefix/task/T1"},          // agent-deck printed worktree_branch before it hung
	} {
		t.Run(c.hang, func(t *testing.T) {
			_, main, task := launchRepo(t)
			t.Setenv("FAKE_HANG", c.hang)
			old := launchTimeout
			launchTimeout = 300 * time.Millisecond
			defer func() { launchTimeout = old }()
			var out, errb bytes.Buffer
			code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb)
			// the refusal path: stderr and exit 1, like every other launch error
			for _, want := range []string{"launch: refused", "timed out", "session T1", "branch " + c.branch, "agent-deck remove T1", "git -C " + main + " worktree remove"} {
				if !strings.Contains(errb.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, errb.String())
				}
			}
			if code != 1 || strings.Contains(out.String(), "refused") {
				t.Errorf("exit %d, stdout %q", code, out.String())
			}
		})
	}
}

func TestLaunchNamesTheParentOfASubSession(t *testing.T) {
	f, main, task := launchRepo(t)
	write(t, filepath.Join(f.dir, "current.json"), `{"id":"beck-1","parent_session_id":"top-1"}`)
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	calls := f.changes()
	if len(calls) != 1 || !reflect.DeepEqual(calls[0][len(calls[0])-3:], []string{"-parent", "top-1", main}) {
		t.Errorf("calls = %q", calls)
	}
}

func TestLaunchRefusals(t *testing.T) {
	cases := []struct {
		name    string
		replace []string
		args    []string
		want    string
		code    int
	}{
		{"subagent mode", []string{"Mode: session", "Mode: subagent"}, nil, "Mode must be session", 1},
		{"methodology unchosen", []string{"Methodology: dev", "Methodology: dev | ultra-dev"}, nil, "Methodology", 1},
		{"no stage owners", []string{"## Stage owners", "## Owners"}, nil, "Stage owners", 1},
		{"no done when", []string{"## Done when", "## Checks"}, nil, "Done when", 1},
		{"model alternatives", []string{"Model: sonnet          Effort: medium", "Model: sonnet | opus     Effort: low | high"}, nil, "no model", 1},
		{"kimi other model", nil, []string{"--model", "opus", "--harness", "kimi"}, "k3-256k", 1},
		{"agy", nil, []string{"--harness", "agy"}, "claude and kimi", 1},
		{"no harness", nil, []string{"--model", "opus"}, "usage", 64},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, _, task := launchRepo(t, c.replace...)
			args := c.args
			if args == nil {
				args = []string{"--harness", "claude"}
			}
			var out, errb bytes.Buffer
			if code := run(append([]string{"launch", task}, args...), &out, &errb); code != c.code || !strings.Contains(out.String()+errb.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
	}
}

func TestLaunchRefusesAnEndedTask(t *testing.T) {
	for name, c := range map[string]struct{ file, body, want string }{
		"closed":  {"closed.json", `{"Reason":"superseded"}`, "task T1 already ended (closed superseded, closed.json); write the new brief under a new task id"},
		"shipped": {"ship.json", `{"ok":true,"pr":7}`, "task T1 already ended (shipped #7, ship.json)"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t)
			write(t, filepath.Join(task, c.file), c.body)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), c.want) {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if ch := f.changes(); len(ch) != 0 {
				t.Errorf("agent-deck launched: %q", ch)
			}
		})
	}
}

func TestLaunchNotEndedStaysAllowed(t *testing.T) {
	for name, body := range map[string]string{"failed ship": `{"ok":false}`, "unreadable ship": "not json"} {
		t.Run(name, func(t *testing.T) {
			f, _, task := launchRepo(t)
			write(t, filepath.Join(task, "ship.json"), body)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
			if len(f.changes()) == 0 {
				t.Error("agent-deck was not launched")
			}
		})
	}
}

func TestLaunchClosedWithoutReason(t *testing.T) {
	_, _, task := launchRepo(t)
	write(t, filepath.Join(task, "closed.json"), "{}")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "already ended (closed, closed.json)") {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
}

func TestLaunchRefusesWithoutAValidBrief(t *testing.T) {
	f, main, task := launchRepo(t)
	var out, errb bytes.Buffer
	if err := os.Remove(filepath.Join(task, "brief.md")); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "refused") {
		t.Errorf("no brief: exit %d: %s", code, out.String())
	}
	if code := run([]string{"launch", "NOPE", "--harness", "claude"}, &out, &errb); code != 1 { // an id with no task directory
		t.Errorf("unknown task: exit %d", code)
	}
	write(t, filepath.Join(task, "brief.md"), launchBrief)
	for _, name := range []string{"report.json", "stop-check.json"} {
		write(t, filepath.Join(task, name), "{}")
		if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), name) {
			t.Errorf("%s present: exit %d: %s", name, code, out.String())
		}
		os.Remove(filepath.Join(task, name))
	}
	write(t, filepath.Join(task, "launch.txt"), "Task T2: implement. Brief: elsewhere\n")
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "launch form") {
		t.Errorf("bad launch.txt: exit %d: %s", code, out.String())
	}
	other := filepath.Join(t.TempDir(), "T9")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(other, "brief.md"), launchBrief)
	if code := run([]string{"launch", other, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), ".horde/tasks") {
		t.Errorf("task dir outside .horde/tasks: exit %d: %s", code, out.String())
	}
	_ = main
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
}
