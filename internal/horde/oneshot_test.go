package horde

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// The delegate skill's before/after check for one-shot agents that write outside a repository.
func TestOneshotScripts(t *testing.T) {
	root, err := filepath.Abs("../../skills/delegate")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, k, scratch := filepath.Join(dir, "a.md"), filepath.Join(dir, "k.md"), filepath.Join(dir, "s")
	link := filepath.Join(dir, "link")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, a, "keep\n\nmove me\n")
	testkit.Write(t, k, "old\n")
	testkit.Write(t, filepath.Join(scratch, "list-1.txt"), a+"\n")
	check := func(want int, contains, name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != want || !strings.Contains(string(out), contains) {
			t.Errorf("%s %v: exit %d want %d with %q: %s", filepath.Base(name), args, got, want, contains, out)
		}
	}
	before, after := filepath.Join(root, "oneshot-before.sh"), filepath.Join(root, "oneshot-after.sh")

	// One file written four ways is one file.
	for _, alias := range []string{a, dir + "//a.md", dir + "/./a.md", link + "/a.md"} {
		testkit.Write(t, filepath.Join(scratch, "list-2.txt"), alias)
		check(1, "OVERLAP: "+a, before, scratch)
	}
	testkit.Write(t, filepath.Join(scratch, "list-2.txt"), k)
	check(0, "snapshot: 2 files", before, scratch)
	check(1, "before.tar exists", before, scratch)

	// Moved line: nothing lost, and a dropped blank line is not a lost line.
	testkit.Write(t, a, "keep\n")
	testkit.Write(t, k, "old\nmove me\n")
	check(0, "lost: 0", after, scratch, k)
	testkit.Write(t, k, "old\n")
	check(1, "LOST: move me", after, scratch, k)
	check(1, "lost: 1", after, scratch)
	check(0, "", "tar", "-xPf", filepath.Join(scratch, "before.tar"))
	if got := testkit.Read(t, a); got != "keep\n\nmove me\n" {
		t.Errorf("undo: %q", got)
	}
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	check(1, "lost: 2", after, scratch, k)

	check(2, "usage", before)
	check(2, "usage", after)
}
