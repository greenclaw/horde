package horde

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// The breaking-change marker, built from parts so commit hooks and scanners do not trip on this file.
var (
	bcSpace = "BREAKING" + " CHANGE:"
	bcDash  = "BREAKING" + "-CHANGE:"
)

// shipText is an accepted task whose ship command touches a side file, and a fake gh that answers
// `gh pr view <n> --json title,body` with title and body, or fails when fail is set.
func shipText(t *testing.T, title, body string, fail bool) (taskDir, side string) {
	t.Helper()
	side = filepath.Join(t.TempDir(), "side")
	_, taskDir, _ = shipFixture(t, shipLabel+"touch "+side+"; echo DONE")
	scratch := t.TempDir()
	answer, _ := json.Marshal(map[string]string{"title": title, "body": body})
	testkit.Write(t, filepath.Join(scratch, "answer"), string(answer)+"\n")
	script := "#!/bin/sh\n" + ghHintSh + "echo \"gh $*\" >> " + filepath.Join(scratch, "log") + "\n"
	if fail {
		script += "echo 'gh: auth failed' >&2; exit 1\n"
	} else {
		script += "cat " + filepath.Join(scratch, "answer") + "\n"
	}
	bin := filepath.Join(scratch, "bin")
	os.Mkdir(bin, 0o755)
	testkit.Write(t, filepath.Join(bin, "gh"), script)
	os.Chmod(filepath.Join(bin, "gh"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_HINT", ghHint)
	usePRText(t)
	return taskDir, side
}

func wantTextRefused(t *testing.T, name, title, body, want string) {
	t.Helper()
	taskDir, side := shipText(t, title, body, false)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: PR text: ") || !strings.Contains(out, want) {
		t.Errorf("%s: want exit 1 naming %q; got %d:\n%s", name, want, code, out)
	}
	if _, err := os.Stat(side); err == nil {
		t.Errorf("%s: the ship command ran", name)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Errorf("%s: a record was written", name)
	}
}

func TestShipPRTextRefusesAIAttribution(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, line := range map[string]string{
		"co-author":      "Co-Authored-By: Claude <noreply@anthropic.com>",
		"indented lower": "  co-authored-by: someone <noreply@anthropic.com>",
		"generated with": "Generated with [Claude Code](https://claude.com/claude-code)",
		"robot":          "🤖 Generated with something",
	} {
		wantTextRefused(t, name, "fix: a thing", "Summary.\n\n"+line+"\n", line)
	}
	wantTextRefused(t, "in the title", "Generated with Claude", "body", "Generated with Claude")
}

func TestShipPRTextRefusesTheBreakingChangeMarker(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, title := range []string{"feat!: drop x", "fix(ship)!: drop y"} {
		wantTextRefused(t, title, title, "body", title)
	}
	for _, line := range []string{bcSpace + " the flag is gone", bcDash + " the flag is gone"} {
		wantTextRefused(t, line, "feat: x", "Summary.\n\n"+line, line)
	}
}

func TestShipPRTextRefusesAWorkPathOnThePersonalSide(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	long := home + "/work/" + strings.Repeat("x", 100)
	wantTextRefused(t, "expanded", "fix: x", "See "+long+" for it", "See "+long[:76])
	taskDir, _ := shipText(t, "fix: x", "See "+long, false)
	if _, out := horde(t, "ship", taskDir, "7"); strings.Contains(out, long[:90]) {
		t.Errorf("more than 80 characters of the line printed:\n%s", out)
	}
	wantTextRefused(t, "tilde", "fix: in ~/work/client", "body", "fix: in ~/work/client")
}

func TestShipPRTextWorkPathPassesOnTheWorkSide(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	taskDir, side := shipText(t, "fix: x", "See ~/work/a and "+home+"/work/b", false)
	main := filepath.Dir(filepath.Dir(filepath.Dir(taskDir))) // <main>/.horde/tasks/<id>
	if err := os.Symlink(filepath.Dir(main), filepath.Join(home, "work")); err != nil {
		t.Fatal(err)
	}
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(side); err != nil {
		t.Error("the ship command did not run")
	}
}

func TestShipPRTextCleanPasses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	taskDir, side := shipText(t, "feat(ship): refuse a thing", "Summary of the change.\n\nMentions claude and a breaking change in prose.\nTask: T1", false)
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(side); err != nil {
		t.Error("the ship command did not run")
	}
}

func TestShipPRTextGhFailureRefuses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	taskDir, side := shipText(t, "", "", true)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: cannot read PR text: ") || !strings.Contains(out, "gh: auth failed") {
		t.Errorf("%d %s", code, out)
	}
	if _, err := os.Stat(side); err == nil {
		t.Error("the ship command ran")
	}
}

// An answer without the title and body fields is unreadable, never a clean text.
func TestShipPRTextAnswerWithoutTheFieldsRefuses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	taskDir, side := shipText(t, "", "", false)
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, gh, "#!/bin/sh\necho '{\"headRefOid\":\"abc\"}'\n")
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "cannot read PR text: ") {
		t.Errorf("%d %s", code, out)
	}
	if _, err := os.Stat(side); err == nil {
		t.Error("the ship command ran")
	}
}

// realPRText is the gh reader. Every other test of this package gets a clean text without a gh call, as setPRHead
// fakes the head; usePRText gives a test the reader back.
var realPRText, realOpenPR = ship.PrText, ship.OpenPR

func init() {
	ship.PrText = func(string, int) (string, string, error) { return "", "", nil }
	ship.OpenPR = func(string, string, string) (int, error) { return 0, nil } // --check: no PR, the generated text is checked
}

func usePRText(t *testing.T) {
	t.Helper()
	old := ship.PrText
	ship.PrText = realPRText
	t.Cleanup(func() { ship.PrText = old })
}

// The integration form reads the PR text too, before anything is recorded or run.
func TestShipTasksPRTextRefusesAndRunsNothing(t *testing.T) {
	r := newQueueRig(t, queueShip)
	a, b, head, review := built(t, r)
	old := ship.PrText
	ship.PrText = func(string, int) (string, string, error) {
		return "A and B", "Co-Authored-By: Claude <noreply@anthropic.com>", nil
	}
	t.Cleanup(func() { ship.PrText = old })
	code, out := shipBoth(t, a, b, head, review)
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: PR text: the body line") {
		t.Errorf("%d %s", code, out)
	}
	if r.ran() != 0 || exists(filepath.Join(a.dir, "ship.json")) || exists(filepath.Join(r.main, ".horde", "integrations")) {
		t.Errorf("something ran or was recorded\n%s", out)
	}
}

// Every offending line is named with every reason, so one edit clears them all.
func TestShipPRTextNamesEveryLineAndReason(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	both := bcSpace + " moved to ~/work/x"
	taskDir, _ := shipText(t, "feat!: x", "Summary.\n"+both+"\n", false)
	code, out := horde(t, "ship", taskDir, "7")
	want := "PR text: the title \"feat!: x\" carries the breaking-change marker; the body line \"" + both + "\" carries the breaking-change marker and a path under the work tree"
	if code != 1 || !strings.Contains(out, want) {
		t.Errorf("want %q; got %d %s", want, code, out)
	}
}

// horde ship <task> checks the text it would open the pull request with before the push, so nothing goes public.
func TestShipWithoutNumberChecksItsOwnTextBeforeThePush(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newQueueRig(t, queueShip)
	a := r.task("A", "a1.txt", "a\n")
	brief := filepath.Join(a.dir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "# Task A: title of A", "# Task A: feat!: title of A", 1))
	code, out := horde(t, "ship", a.dir)
	if code != 1 || !strings.Contains(out, "PR text: the title \"feat!: title of A\" carries the breaking-change marker") || !strings.Contains(out, "nothing was pushed") {
		t.Errorf("%d %s", code, out)
	}
	log, _ := os.ReadFile(filepath.Join(r.fake, "log"))
	if strings.Contains(string(log), "pr create") || r.originRef("refs/heads/task/A") != "" || r.ran() != 0 {
		t.Errorf("pushed, opened or ran\n%s\n%s", log, out)
	}
}

// checkRig is a done rig whose gh lists open pull request #7 of the task branch with the given title and body.
func checkRig(t *testing.T, title, body string) *doneRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	r := newDoneRig(t)
	answer, _ := json.Marshal(map[string]string{"title": title, "body": body})
	testkit.Write(t, filepath.Join(r.fake, "text"), string(answer)+"\n")
	bin := t.TempDir()
	testkit.Executable(t, filepath.Join(bin, "gh"), "#!/bin/sh\n"+ghHintSh+`echo "gh $*" >> "$FAKE/log"
case "$1 $2" in
"pr list") echo '[{"number":7,"state":"OPEN","baseRefName":"main","isCrossRepository":false}]' ;;
"pr view") cat "$FAKE/text" ;;
*) exit 1 ;;
esac
`)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	old, oldOpen := ship.PrText, ship.OpenPR
	ship.PrText, ship.OpenPR = realPRText, realOpenPR
	t.Cleanup(func() { ship.PrText, ship.OpenPR = old, oldOpen })
	return r
}

// --check reads the open pull request's text and counts it as one more check.
func TestShipCheckReadsTheOpenPRText(t *testing.T) {
	r := checkRig(t, "fix: x", "Summary.\nCo-Authored-By: Claude <noreply@anthropic.com>\n")
	code, out := r.shipLocal("echo DONE", "--check", r.task)
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: task T1: PR text: the body line \"Co-Authored-By: Claude") || strings.Contains(out, "ready") {
		t.Errorf("%d %s", code, out)
	}
	if log := r.log(); !strings.Contains(log, "gh pr view 7 --json title,body") || strings.Contains(log, "pr create") || strings.Contains(log, "git push") {
		t.Errorf("%s", log)
	}
	r = checkRig(t, "fix: x", "Summary.\n\nTask: T1")
	if code, out := r.shipLocal("echo DONE", "--check", r.task); code != 0 || out != "ready: 7 check(s) passed\n" {
		t.Errorf("clean: %d %q", code, out)
	}
}

// Without a pull request, --check checks the text the one-argument form would open it with, as that form does before
// its push.
func TestShipCheckWithoutAPRChecksTheTextItWouldOpen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newDoneRig(t)
	brief := filepath.Join(r.task, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "# Task T1: x", "# Task T1: feat!: x", 1))
	code, out := r.shipLocal("echo DONE", "--check", r.task)
	if code != 1 || !strings.Contains(out, "not accepted, nothing was run: task T1: PR text: the title \"feat!: x\" carries the breaking-change marker") {
		t.Errorf("%d %s", code, out)
	}
	r.nothingShipped("generated text", out)
}
