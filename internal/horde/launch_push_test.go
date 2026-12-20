package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

func TestLaunchRefusesAPushCheckNamingAnotherBranch(t *testing.T) {
	f, main, task := launchRepo(t, "- Behaviour: it works", "- `git push -u origin task/T1` exits 0")
	var out, errb bytes.Buffer
	want := "the Done-when push check names task/T1, but the task branch is feature/task/T1: write git push -u origin feature/task/T1 or git push -u origin <your task branch>"
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), want) {
		t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if ch := f.changes(); len(ch) != 0 {
		t.Errorf("agent-deck launched: %q", ch)
	}
	if b := testkit.Git(t, main, "branch", "--list", "*task/T1"); b != "" {
		t.Errorf("branch created: %q", b)
	}
	if _, err := os.Stat(filepath.Join(task, "launch.txt")); err == nil {
		t.Error("launch.txt written")
	}
}

func TestLaunchAcceptsThePushCheckOfTheTaskBranch(t *testing.T) {
	for _, line := range []string{"- `git push -u origin feature/task/T1` exits 0", "- `git push -u origin <your task branch>` exits 0", "- Behaviour: it works"} {
		t.Run(line, func(t *testing.T) {
			_, _, task := launchRepo(t, "- Behaviour: it works", line)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
		})
	}
}

func TestLaunchPushCheckFollowsTheBranchPrefix(t *testing.T) {
	f, _, task := launchRepo(t, "- Behaviour: it works", "- `git push -u origin task/T1` exits 0")
	if err := os.MkdirAll(filepath.Join(f.home, ".agent-deck"), 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(f.home, ".agent-deck", "config.toml"), "[worktree]\nbranch_prefix = \"\"\n")
	var out, errb bytes.Buffer
	run([]string{"launch", task, "--harness", "claude"}, &out, &errb) // the fake adds only feature/ trees: the exit is not this test's
	if strings.Contains(errb.String(), "push check") {
		t.Errorf("task/T1 refused under an empty prefix: %s", errb.String())
	}
	// agent-deck was called with -w task/T1: the launch got past the push check under the empty prefix
	if ch := f.changes(); len(ch) != 1 || !strings.Contains(strings.Join(ch[0], " "), "-w task/T1") {
		t.Errorf("launch never reached agent-deck: calls %q, stderr %s", ch, errb.String())
	}
}
