package horde

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/repo"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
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
	want := "Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): merge <!-- " // label and comment kept, whatever the comment says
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

// none only switches horde gate's regeneration off, so a beck may set it; every command value stays refused.
func TestProfileSetRegenerableNone(t *testing.T) {
	main, p := profileSetRepo(t, "# p\nRegenerable: TODO (default: none) <!-- derived: x --><!-- kept -->\n")
	if code, out := profileSet(main, "Regenerable", "none"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != "# p\nRegenerable: none<!-- kept -->\n" {
		t.Errorf("profile:\n%s", got)
	}
}

// an appended labelled key stays off for the gate's reader, and --value-file follows the same rule as the argument.
func TestProfileSetRegenerableForms(t *testing.T) {
	main, p := profileSetRepo(t, "# p\n")
	v := filepath.Join(main, ".horde", "v")
	testkit.Write(t, v, "a.txt -> sh x\n")
	if code, out := profileSet(main, "Regenerable", "--value-file", v); code != 1 || !strings.Contains(out, "refused Regenerable") {
		t.Errorf("command from a file: exit %d: %s", code, out)
	}
	testkit.Write(t, v, "none\n")
	if code, out := profileSet(main, "Regenerable", "--value-file", v); code != 0 {
		t.Fatalf("none from a file: exit %d: %s", code, out)
	}
	testkit.Write(t, p, "# p\n")
	if code, out := profileSet(main, "Regenerable (x -> sh y)", "none"); code != 0 {
		t.Fatalf("labelled: exit %d: %s", code, out)
	}
	if r, err := repo.ParseRegenerable([]byte(testkit.Read(t, p))); err != nil || r != (repo.Regenerable{}) {
		t.Errorf("gate reads %+v, %v", r, err)
	}
}

// none only narrows what may change after acceptance, so a beck may set it; every other value stays refused.
func TestProfileSetPostAcceptNone(t *testing.T) {
	for _, before := range []string{"# p\nPost-accept paths: docs/** <!-- kept -->\n", "# p\n"} {
		main, p := profileSetRepo(t, before)
		t.Setenv(beckRepoEnv, main)
		for _, key := range []string{"Post-accept paths", "Post-accept paths (docs/**)"} {
			if code, out := profileSet(main, key, "none"); code != 0 {
				t.Fatalf("%s: exit %d: %s", key, code, out)
			}
			if got := repo.ParsePostAcceptPaths([]byte(testkit.Read(t, p))); len(got) != 0 {
				t.Errorf("%s: the readers take %q", key, got)
			}
		}
		for _, v := range []string{"docs/**", "None", "none, docs/**"} {
			if code, out := profileSet(main, "Post-accept paths", v); code != 1 || !strings.Contains(out, "refused Post-accept paths") {
				t.Errorf("%q: exit %d: %s", v, code, out)
			}
		}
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
		{"Post-accept paths", "**"}, {"- post-accept paths", "docs/**"},
		{"- Ship command", "make ship"}, {"- - Ship command", "x"}, {"* Code dirs", "none"}, {"  + Beck", "on"},
		{"Regenerable", "a.txt -> sh x"}, {"Regenerable", "None"}, {"Regenerablex", "none"},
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

func TestProfileSetLineForms(t *testing.T) {
	for _, c := range []struct{ before, key, value, after string }{
		{"Tests (unit, fast): make t\n", "Tests", "make all", "Tests (unit, fast): make all\n"},
		{"Foo (note: x): v\n", "Foo", "new", "Foo (note: x): new\n"},
		{"Lint: a <!-- one --> <!-- two -->\n", "Lint", "b", "Lint: b <!-- one --> <!-- two -->\n"},
		{"Post_accept: a\n", "Post_accept", "b", "Post_accept: b\n"},
		{"Setup: uv sync <!-- derived: uv.lock --> <!-- tmpl -->\n", "Setup", "make setup", "Setup: make setup <!-- tmpl -->\n"},
	} {
		main, p := profileSetRepo(t, c.before)
		if code, out := profileSet(main, c.key, c.value); code != 0 {
			t.Errorf("%q: exit %d: %s", c.before, code, out)
		}
		if got := testkit.Read(t, p); got != c.after {
			t.Errorf("%q: profile %q, want %q", c.before, got, c.after)
		}
	}
}

func TestProfileSetRefusesShadowedLine(t *testing.T) { // an earlier "Lint extra" line is what the readers would take
	main, p := profileSetRepo(t, "Lint extra: a\n")
	if code, out := profileSet(main, "Lint", "b"); code != 1 || !strings.Contains(out, "refused") {
		t.Errorf("exit %d: %s", code, out)
	}
	if got := testkit.Read(t, p); got != "Lint extra: a\n" {
		t.Errorf("profile changed: %q", got)
	}
}

func TestProfileSetNoBeckNoLogDirEqMissingProfile(t *testing.T) {
	main, p := profileSetRepo(t, profileMD)
	var out, errb bytes.Buffer
	if code := run([]string{"profile", "set", "Lint", "x", "--dir=" + main}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if profileField(testkit.Read(t, p), "Lint") != "x" {
		t.Errorf("--dir= not used")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HORDE_HOME"), "beck", "log.jsonl")); !os.IsNotExist(err) {
		t.Errorf("log row without a beck: %v", err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if code, out := profileSet(main, "Lint", "x"); code != 1 || !strings.Contains(out, "horde init") {
		t.Errorf("missing profile: exit %d: %s", code, out)
	}
}

func TestProfileSetRefusesMarkerOnlyKey(t *testing.T) {
	for _, text := range []string{"", profileMD} {
		main, p := profileSetRepo(t, text)
		for _, key := range []string{"- ", "* ", "  + "} {
			if code, out := profileSet(main, key, "x"); code != 1 || !strings.Contains(out, "refused") {
				t.Errorf("%q: exit %d: %s", key, code, out)
			}
		}
		if got := testkit.Read(t, p); got != text {
			t.Errorf("profile changed: %q", got)
		}
	}
}

func TestProfileSetBeckStatErrorFails(t *testing.T) { // an unreadable beck dir is not "no beck"
	main, p := profileSetRepo(t, profileMD)
	dir := filepath.Join(os.Getenv("HORDE_HOME"), "beck")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, beckID(main)+".json"), "{}\n")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	code, out := profileSet(main, "Lint", "x")
	if code != 1 || !strings.Contains(out, "profile: written, but the dispatcher log row failed") {
		t.Errorf("exit %d: %s", code, out)
	}
	if profileField(testkit.Read(t, p), "Lint") != "x" {
		t.Errorf("profile not written")
	}
}

func TestBeckExcludesProfile(t *testing.T) {
	if !slices.Contains(beckExcluded, "horde profile *") || slices.Contains(beckExcluded, "horde beck *") {
		t.Errorf("beckExcluded = %q", beckExcluded)
	}
}
