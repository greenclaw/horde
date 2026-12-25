package horde

import (
	"bytes"
	"strings"
	"testing"
)

// A Done-when line is the executor's to read and repair: another branch, a placeholder, a glob and an exit code behind
// several commands no longer stop the launch or warn.
func TestLaunchLeavesTheDoneWhenCommandsToTheExecutor(t *testing.T) {
	for _, line := range []string{
		"- `git push -u origin task/other` exits 0",
		"- `git push -u origin <your task branch>` exits 0",
		"- `go test <the touched packages>` passes",
		"- `ls docs/*.md` passes",
		"- `go vet ./...` and `grep -q x y` exits 1",
	} {
		t.Run(line, func(t *testing.T) {
			_, _, task := launchRepo(t, "- Behaviour: it works", line)
			var out, errb bytes.Buffer
			if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 || strings.Contains(errb.String(), "Done-when") {
				t.Errorf("exit %d: %s%s", code, out.String(), errb.String())
			}
		})
	}
}

func TestLaunchFollowsAnEmptyBranchPrefix(t *testing.T) {
	f, _, task := launchRepo(t, "", "")
	f.config("[worktree]\nbranch_prefix = \"\"\n")
	t.Setenv("FAKE_BRANCH", "task/T1")
	var out, errb bytes.Buffer
	if code := run([]string{"launch", task, "--harness", "claude"}, &out, &errb); code != 0 {
		t.Errorf("exit %d under an empty prefix: %s%s", code, out.String(), errb.String())
	}
	if ch := f.changes(); len(ch) != 1 || !strings.Contains(strings.Join(ch[0], " "), "-w task/T1") {
		t.Errorf("calls %q, stderr %s", ch, errb.String())
	}
}
