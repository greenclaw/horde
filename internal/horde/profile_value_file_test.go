package horde

import (
	"path/filepath"
	"strings"
	"testing"

	"horde/internal/testkit"
)

// A value with a backtick keeps the whole command line sandboxed (Claude Code's excludedCommands matching, BECK-SBX), so
// the value can come from a file.
func TestProfileSetValueFile(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	f := filepath.Join(t.TempDir(), "value.txt")
	testkit.Write(t, f, "run `make smoke` then \"ok\"\n")
	if code, out := profileSet(main, "Smoke skill or command", "--value-file", f); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := profileField(testkit.Read(t, p), "Smoke skill or command"); got != "run `make smoke` then \"ok\"" {
		t.Errorf("value = %q", got)
	}
}

func TestProfileSetValueFileRefusals(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	dir := t.TempDir()
	two, empty := filepath.Join(dir, "two"), filepath.Join(dir, "empty")
	testkit.Write(t, two, "a\nBeck: on\n")
	testkit.Write(t, empty, "\n")
	for _, args := range [][]string{
		{"Lint", "--value-file", filepath.Join(dir, "missing")},
		{"Lint", "--value-file", two},
		{"Lint", "--value-file", empty},
		{"Beck", "--value-file", two},
	} {
		if code, out := profileSet(main, args...); code != 1 || !strings.Contains(out, "refused") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if code, out := profileSet(main, "Lint", "--value-file", two, "extra"); code != 64 {
		t.Errorf("value words after --value-file: exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != profileMD {
		t.Errorf("profile changed:\n%s", got)
	}
}
