package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"horde/internal/ship"
	"horde/internal/testkit"
)

// profileSetRepo is a repository whose profile is text; it returns the main checkout and the profile path.
func profileSetRepo(t *testing.T, text string) (string, string) {
	t.Helper()
	t.Setenv("HORDE_HOME", t.TempDir())
	mainDir, _ := testkit.Repo(t)
	if err := os.MkdirAll(filepath.Join(mainDir, ".horde"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(mainDir, ".horde", "profile.md")
	testkit.Write(t, p, text)
	return mainDir, p
}

func profileSet(dir string, args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := run(append(append([]string{"profile", "set"}, args...), "--dir", dir), &out, &errb)
	return code, out.String() + errb.String()
}

func TestProfileSetSyncedTODOForm(t *testing.T) {
	synced, _ := syncProfile("# p\n## Executors\nDelegation policy: x\n", profileMD)
	main, p := profileSetRepo(t, synced)
	if code, out := profileSet(main, "Ship by gate", "on"); code != 0 || !strings.Contains(out, "profile: Ship by gate: off -> on") {
		t.Fatalf("exit %d: %s", code, out)
	}
	got := testkit.Read(t, p)
	if profileField(got, "Ship by gate") != "on" || !strings.Contains(got, "\nShip by gate: on <!-- on: a clean horde gate") {
		t.Errorf("profile:\n%s", got)
	}
	if strings.Count(got, "Ship by gate:") != 1 {
		t.Errorf("line duplicated:\n%s", got)
	}
}

func TestProfileSetLabelledShipCommand(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	if code, out := profileSet(main, "ship command", "merge"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	want := "Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): merge <!-- none:"
	if got := testkit.Read(t, p); !strings.Contains(got, want) || strings.Count(got, "Ship command") != 1 {
		t.Errorf("profile:\n%s", got)
	}
	if got := ship.ShipCommand(p); got != "merge" { // the reader horde ship uses sees the whole value
		t.Errorf("ShipCommand = %q", got)
	}
	if code, out := profileSet(main, "Ship command", "none"); code != 0 {
		t.Fatalf("none: exit %d: %s", code, out)
	}
}

func TestProfileSetAppendsMissingKey(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	if code, out := profileSet(main, "Lint", "make lint", "semgrep"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if code, out := profileSet(main, "New key", "x"); code != 0 || !strings.Contains(out, "New key:  -> x") {
		t.Fatalf("exit %d: %s", code, out)
	}
	got := testkit.Read(t, p)
	if profileField(got, "Lint") != "make lint semgrep" || !strings.HasSuffix(got, "\nNew key: x\n") {
		t.Errorf("profile:\n%s", got)
	}
}

func TestProfileSetRefusals(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	for _, args := range [][]string{
		{"Beck", "off"}, {"Code dirs", "none"}, {"Open dirs", "docs"}, {"beck", "on"}, {" Code dirs", "none"},
		{"Code dirs (x)", "none"}, {"Ship command", "make ship"}, {"Ship commandX", "merge"},
		{"Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number)", "make ship"},
		{"- Ship command", "make ship"}, {"* Code dirs", "none"}, {"  + Beck", "on"},
		{"Lint\nBeck", "on"}, {"", "x"}, {"a:b", "x"}, {"a <!-- c", "x"}, {"Lint", ""}, {"Lint", "a\nBeck: on"},
	} {
		if code, out := profileSet(main, args...); code != 1 || !strings.Contains(out, "refused") {
			t.Errorf("%q: exit %d: %s", args, code, out)
		}
	}
	if got := testkit.Read(t, p); got != profileMD {
		t.Errorf("profile changed:\n%s", got)
	}
}

func TestProfileSetLogsWhenBeck(t *testing.T) {
	main, _ := profileSetRepo(t, profileMD)
	data := os.Getenv("HORDE_HOME")
	if err := os.MkdirAll(filepath.Join(data, "beck"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(data, "beck", beckID(main)+".json"), "{}\n")
	if code, out := profileSet(main, "Ship by gate", "on"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	log := testkit.Read(t, filepath.Join(data, "beck", "log.jsonl"))
	if !strings.Contains(log, `"event":"profile-set"`) || !strings.Contains(log, `"key":"Ship by gate"`) || !strings.Contains(log, `"new":"on"`) {
		t.Errorf("log: %s", log)
	}
}

func TestProfileSetListLineAndDirWord(t *testing.T) {
	main, p := profileSetRepo(t, "# p\n  - Lint: old <!-- c -->\n")
	if code, out := profileSet(main, "Lint", "a", "--dir", "b"); code != 0 || !strings.Contains(out, "Lint: old -> a --dir b") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != "# p\n  - Lint: a --dir b <!-- c -->\n" {
		t.Errorf("profile:\n%s", got)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"profile", "set", "Lint", "x", "--dir"}, &out, &errb); code != 64 {
		t.Errorf("bare --dir: exit %d", code)
	}
}

func TestBeckExcludesProfile(t *testing.T) {
	if !slices.Contains(beckExcluded, "horde profile *") || slices.Contains(beckExcluded, "horde beck *") {
		t.Errorf("beckExcluded = %q", beckExcluded)
	}
}
