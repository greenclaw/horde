package horde

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/ship"
	"github.com/greenclaw/horde/internal/testkit"
)

// shipFixture is an accepted task T1 in a main checkout whose profile has the given ship command line.
// The stop check recorded a committed (not dirty) tree at head; ship.PrHead fakes what `gh pr view` answers.
func shipFixture(t *testing.T, profileLine string) (mainDir, taskDir, head string) {
	t.Helper()
	mainDir, taskDir = testkit.TaskFixture(t)
	testkit.SetPackageReview(t, taskDir, "none")
	writeReport(t, taskDir, goodReport())
	head = testkit.Git(t, mainDir, "rev-parse", "HEAD")
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": false`)
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "# p\n\n## Ship\n"+profileLine+"\n")
	setPRHead(t, head, nil)
	return mainDir, taskDir, head
}

func stopCheckWith(t *testing.T, taskDir, fields string) {
	t.Helper()
	sum := report.FileSum(filepath.Join(taskDir, "report.json"))
	if fields != "" {
		fields = ", " + fields
	}
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "report_sha256": "`+sum+`"`+fields+`}`)
}

func setPRHead(t *testing.T, head string, err error) {
	t.Helper()
	old := ship.PrHead
	ship.PrHead = func(string, int, time.Duration) (ship.PrInfo, error) { return ship.PrInfo{Oid: head}, err }
	t.Cleanup(func() { ship.PrHead = old })
}

func readShip(t *testing.T, path string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(testkit.Read(t, path)), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

const shipLabel = "Ship command (the lead runs it through `horde ship`; `{pr}` is the pull request number): "

func TestShipRefusesUnacceptedWorkAndRunsNothing(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, "")
	side := filepath.Join(t.TempDir(), "side")
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), shipLabel+"touch "+side+"; echo DONE\n")
	os.Remove(filepath.Join(taskDir, "stop-check.json"))
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "stop-check.json") {
		t.Errorf("%d %s", code, out)
	}
	if _, err := os.Stat(side); err == nil {
		t.Error("the ship command ran for unaccepted work")
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Error("a record was written")
	}
}

func TestShipRefusesBlockedOrFailedReportAndRunsNothing(t *testing.T) {
	for _, status := range []string{"blocked", "failed"} {
		mainDir, taskDir, _ := shipFixture(t, "")
		side := filepath.Join(t.TempDir(), "side")
		testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), shipLabel+"touch "+side+"; echo DONE\n")
		rep := goodReport()
		rep["status"], rep["summary"] = status, "cannot go on"
		writeReport(t, taskDir, rep)
		stopCheckWith(t, taskDir, `"head": "`+testkit.Git(t, mainDir, "rev-parse", "HEAD")+`", "dirty": false`)
		code, out := horde(t, "ship", taskDir, "7")
		if code != 1 || !strings.Contains(out, "the executor reports status "+status) {
			t.Errorf("%s: %d %s", status, code, out)
		}
		if _, err := os.Stat(side); err == nil {
			t.Errorf("%s: the ship command ran", status)
		}
	}
}

func TestShipNoCommandInProfile(t *testing.T) {
	for _, v := range []string{"none", "NONE", "None  ", "TODO", "TODO, or \"none\"", "", "`none`", "\"none\"", "none <!-- no ship -->"} {
		_, taskDir, _ := shipFixture(t, shipLabel+v)
		code, out := horde(t, "ship", taskDir, "7")
		if code != 1 || !strings.Contains(out, "no ship command") {
			t.Errorf("%q: %d %s", v, code, out)
		}
	}
	mainDir, taskDir, _ := shipFixture(t, "x")
	os.Remove(filepath.Join(mainDir, ".horde", "profile.md"))
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "no ship command") {
		t.Errorf("missing profile: %d %s", code, out)
	}
	_, taskDir, _ = shipFixture(t, "# nothing about ship here")
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "no ship command") {
		t.Errorf("missing line: %d %s", code, out)
	}
}

func TestShipSubstitutesPRAndRecordsSuccess(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"`echo pr={pr} $HORDE_PR $HORDE_PR_HEAD; echo working; echo DONE`  <!-- c -->")
	code, out := horde(t, "ship", taskDir, "042")
	if code != 0 || !strings.Contains(out, "pr=42 42 "+head) {
		t.Fatalf("%d %s", code, out)
	}
	m := readShip(t, filepath.Join(taskDir, "ship.json"))
	want := map[string]any{"pr": float64(42), "command": "echo pr=42 $HORDE_PR $HORDE_PR_HEAD; echo working; echo DONE",
		"exit": float64(0), "last_line": "DONE", "ok": true, "pr_head": head, "head": head}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s: got %v want %v", k, m[k], v)
		}
	}
	if m["started_at"] == nil || m["finished_at"] == nil {
		t.Errorf("%v", m)
	}
	_ = mainDir
}

func TestShipPRMustBeDigits(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	for _, pr := range []string{"x", "1a", "-3", "", "1 2"} {
		if code, _ := horde(t, "ship", taskDir, pr); code != 64 {
			t.Errorf("%q: %d", pr, code)
		}
	}
	if code, _ := horde(t, "ship"); code != 64 {
		t.Errorf("no arguments: %d", code)
	}
}

func TestShipPassesExitCodeThroughAndRecordsFailure(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo CHECKS FAILED; exit 2")
	code, _ := horde(t, "ship", taskDir, "7")
	if code != 2 {
		t.Errorf("exit %d", code)
	}
	m := readShip(t, filepath.Join(taskDir, "ship.json"))
	if m["exit"] != float64(2) || m["ok"] != false || m["last_line"] != "CHECKS FAILED" {
		t.Errorf("%v", m)
	}
}

func TestShipExitZeroWithoutDoneIsAFailure(t *testing.T) {
	for _, c := range []string{"echo merged", "echo DONE; echo more", "echo DONE.", "echo DONEX", "true"} {
		_, taskDir, _ := shipFixture(t, shipLabel+c)
		code, out := horde(t, "ship", taskDir, "7")
		if code != 1 || !strings.Contains(out, "DONE") {
			t.Errorf("%q: %d %s", c, code, out)
		}
		if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["ok"] != false || m["exit"] != float64(0) {
			t.Errorf("%q: %v", c, m)
		}
	}
	// trailing spaces, CR and blank lines after DONE do not count
	_, taskDir, _ := shipFixture(t, shipLabel+`printf 'DONE  \r\n\n'`)
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestShipSecondRunOverwritesTheRecord(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo bad; exit 5")
	horde(t, "ship", taskDir, "7")
	testkit.Write(t, filepath.Join(filepath.Dir(filepath.Dir(taskDir)), "profile.md"), shipLabel+"echo DONE\n")
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["ok"] != true {
		t.Errorf("%v", m)
	}
}

func TestShipNoTaskRecordPath(t *testing.T) {
	mainDir, _, head := shipFixture(t, shipLabel+"echo DONE")
	t.Chdir(mainDir)
	code, out := horde(t, "ship", "--no-task", "9")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	m := readShip(t, filepath.Join(mainDir, ".horde", "ships", "9.json"))
	if m["pr"] != float64(9) || m["ok"] != true || m["pr_head"] != head {
		t.Errorf("%v", m)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".horde", "tasks", "T1", "ship.json")); err == nil {
		t.Error("task record written for --no-task")
	}
}

func TestShipNoTaskSkipsAcceptance(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	os.Remove(filepath.Join(taskDir, "stop-check.json"))
	t.Chdir(mainDir)
	if code, out := horde(t, "ship", "--no-task", "9"); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestShipUnknownPRHeadRefuses(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"touch "+filepath.Join(t.TempDir(), "x")+"; echo DONE")
	setPRHead(t, "", os.ErrDeadlineExceeded)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 3 || !strings.Contains(out, "unknown") {
		t.Errorf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
		t.Error("record written")
	}
}

func TestShipHeadMismatchRefusesWhenCommitted(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	setPRHead(t, strings.Repeat("d", 40), nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, strings.Repeat("d", 40)) || !strings.Contains(out, head) || !strings.Contains(out, "claim completion again") {
		t.Errorf("%d %s", code, out)
	}
}

// taskMode puts a Mode line into the task's brief.
func taskMode(t *testing.T, taskDir, mode string) {
	t.Helper()
	p := filepath.Join(taskDir, "brief.md")
	testkit.Write(t, p, strings.Replace(testkit.Read(t, p), "## Stage owners", "## Run config\nMode: "+mode+"\n\n## Stage owners", 1))
}

// A session-mode executor commits itself: a dirty tree at the stop check (one stray untracked file) or no recorded
// head never lets another head than the accepted one ship (2026-12-24).
func TestShipSessionModeAlwaysHoldsTheHeadRule(t *testing.T) {
	const old = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for name, c := range map[string]struct{ fields, want string }{
		"dirty":   {`"head": "` + old + `", "dirty": true`, "the accepted work is at " + old},
		"no head": {"", "stop-check.json has no head"},
	} {
		for _, mode := range []string{"session", "", "subagent-x", "subagent | session"} { // only an exact subagent is not held
			_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
			if mode != "" {
				taskMode(t, taskDir, mode)
			}
			stopCheckWith(t, taskDir, c.fields)
			setPRHead(t, strings.Repeat("b", 40), nil)
			code, out := horde(t, "ship", taskDir, "7")
			if code != 1 || !strings.Contains(out, c.want) || !strings.Contains(out, "claim completion again") {
				t.Errorf("%s, mode %q: %d %s", name, mode, code, out)
			}
			if _, err := os.Stat(filepath.Join(taskDir, "ship.json")); err == nil {
				t.Errorf("%s, mode %q: shipped", name, mode)
			}
		}
	}
	_, taskDir, head := shipFixture(t, shipLabel+"echo DONE") // the accepted head itself ships
	taskMode(t, taskDir, "session")
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": true`)
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 || !strings.Contains(out, "only the accepted head ships") {
		t.Errorf("the accepted head: %d %s", code, out)
	}
	// so a review must be on that head
	testkit.SetPackageReview(t, taskDir, "lead (fresh reviewer)")
	review := filepath.Join(t.TempDir(), "review.md")
	testkit.Write(t, review, "no findings\n")
	stopCheckWith(t, taskDir, `"head": "`+old+`", "dirty": false`)
	if code, out := horde(t, "review", taskDir, "reviewer", review); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": true`)
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "no review recorded on the accepted head") {
		t.Errorf("a review of another head: %d %s", code, out)
	}
}

func TestShipDirtyTreeSkipsHeadRuleWithNote(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	taskMode(t, taskDir, "subagent") // the lead commits a subagent's work
	stopCheckWith(t, taskDir, `"head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "dirty": true`)
	setPRHead(t, strings.Repeat("b", 40), nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 || !strings.Contains(out, "note") {
		t.Errorf("%d %s", code, out)
	}
}

func TestShipOldStopCheckIsTreatedAsDirtyWithNote(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	taskMode(t, taskDir, "subagent")
	stopCheckWith(t, taskDir, "")
	setPRHead(t, strings.Repeat("b", 40), nil)
	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 || !strings.Contains(out, "note") {
		t.Errorf("%d %s", code, out)
	}
}

// A rebase or checkout rewrites modification times: horde ship does not look at them, only at a changed report.json.
func TestShipIgnoresFileTimesButNotAReportChange(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "changed later\n")
	testkit.Write(t, filepath.Join(taskDir, "stop-check.json"), `{"ok": true, "tree": "`+mainDir+`", "checked_at": "2020-01-01T00:00:00Z", "head": "`+head+`", "dirty": false, "report_sha256": "`+report.FileSum(filepath.Join(taskDir, "report.json"))+`"}`)
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("file times judged: %d %s", code, out)
	}
	r := goodReport()
	r["summary"] = "edited"
	writeReport(t, taskDir, r)
	if code, out := horde(t, "ship", taskDir, "7"); code != 1 || !strings.Contains(out, "changed after the stop check") {
		t.Errorf("%d %s", code, out)
	}
}

func TestStopCheckRecordsHeadAndDirty(t *testing.T) {
	mainDir, taskDir := testkit.TaskFixture(t)
	testkit.Write(t, filepath.Join(mainDir, ".git", "info", "exclude"), ".horde/\n") // as horde init does: untracked files count as dirty
	writeReport(t, taskDir, goodReport())
	hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, nil))
	var sc map[string]any
	json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "stop-check.json"))), &sc)
	if sc["head"] != testkit.Git(t, mainDir, "rev-parse", "HEAD") || sc["dirty"] != false {
		t.Errorf("%v", sc)
	}
	testkit.Write(t, filepath.Join(mainDir, "a.txt"), "xxxx\n")
	if _, o := hookRun(t, "stop", testkit.StopEvent(mainDir, testkit.ExecTranscript(t, mainDir), testkit.Claim, nil)); o != "" {
		t.Fatal(o)
	}
	json.Unmarshal([]byte(testkit.Read(t, filepath.Join(taskDir, "stop-check.json"))), &sc)
	if sc["dirty"] != true {
		t.Errorf("tracked change must mark dirty: %v", sc)
	}
}

func TestVersionPrintsCommit(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "horde")
	for flag, want := range map[string]string{
		"-buildvcs=false": "unknown", // neither -X nor a module version
		"-ldflags=-X github.com/greenclaw/horde/internal/buildinfo.Commit=abc1234": "abc1234",
	} {
		if out, err := exec.Command("go", "build", flag, "-o", bin, "../../cmd/horde").CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if out, err := exec.Command(bin, "version").Output(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s: %v %q, want %q", flag, err, out, want)
		}
	}
}

var realPRHead = ship.PrHead

func TestShipOkIsFalseWhenExitIsNonZeroEvenAfterDone(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE; exit 3")
	if code, _ := horde(t, "ship", taskDir, "7"); code != 3 {
		t.Errorf("exit %d", code)
	}
	if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["ok"] != false || m["exit"] != float64(3) || m["last_line"] != "DONE" {
		t.Errorf("%v", m)
	}
}

func TestShipCommandThatCannotStartOrIsKilledRecordsExitOne(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	old := ship.Shell
	ship.Shell = "/nonexistent/sh"
	code, _ := horde(t, "ship", taskDir, "7")
	ship.Shell = old
	if code != 1 {
		t.Errorf("cannot start: exit %d", code)
	}
	if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["exit"] != float64(1) || m["ok"] != false {
		t.Errorf("cannot start: %v", m)
	}
	_, taskDir, _ = shipFixture(t, shipLabel+"kill -9 $$")
	if code, _ := horde(t, "ship", taskDir, "7"); code != 1 {
		t.Errorf("killed: exit %d", code)
	}
	if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["exit"] != float64(1) || m["ok"] != false {
		t.Errorf("killed: %v", m)
	}
}

func TestShipDoneWithoutTrailingNewlineCounts(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"printf 'x\\nDONE'")
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Errorf("%d %s", code, out)
	}
	if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["ok"] != true || m["last_line"] != "DONE" {
		t.Errorf("%v", m)
	}
}

func TestShipCommandAndGhRunInTheMainCheckout(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"pwd > $HORDE_CWD_FILE; echo DONE")
	scratch := t.TempDir()
	cmdCwd, ghCwd := filepath.Join(scratch, "cmd"), filepath.Join(scratch, "gh")
	t.Setenv("HORDE_CWD_FILE", cmdCwd)
	bin := filepath.Join(scratch, "bin")
	os.Mkdir(bin, 0o755)
	testkit.Write(t, filepath.Join(bin, "gh"), "#!/bin/sh\n"+ghHintSh+"pwd > "+ghCwd+"\necho '{\"headRefOid\":\""+head+"\"}'\n")
	t.Setenv("GH_HINT", ghHint)
	os.Chmod(filepath.Join(bin, "gh"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ship.PrHead = realPRHead
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	for _, f := range []string{cmdCwd, ghCwd} {
		got, _ := filepath.EvalSymlinks(strings.TrimSpace(testkit.Read(t, f)))
		if got != mainDir {
			t.Errorf("%s ran in %s, want %s", filepath.Base(f), got, mainDir)
		}
	}
}

func TestShipRecordHeadIsMainHeadAfterTheRunNotThePRHead(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"git -c user.name=t -c user.email=t@example.invalid commit --allow-empty -qm moved && echo DONE")
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	m := readShip(t, filepath.Join(taskDir, "ship.json"))
	now := testkit.Git(t, mainDir, "rev-parse", "HEAD")
	if m["head"] != now || m["head"] == head || m["pr_head"] != head {
		t.Errorf("head %v pr_head %v, main HEAD now %s, pr head %s", m["head"], m["pr_head"], now, head)
	}
}

// lagClock is the fake clock shipLagSeq installs; the fake sleep advances it.
var lagClock time.Time

// shipLag sets up the lag scenario: oldCalls gh answers with an old sha, then the pushed one.
func shipLag(t *testing.T, mainDir, head string, oldCalls int, cross bool, ref string) (seen string, old string) {
	t.Helper()
	old = strings.Repeat("a", 40)
	seq := make([]string, oldCalls, oldCalls+1)
	for i := range seq {
		seq[i] = old
	}
	return shipLagSeq(t, mainDir, cross, ref, append(seq, head)...), old
}

// shipLagSeq: a real bare origin holding branch "pr-branch" at HEAD, a fake gh whose n-th answer is seq[n-1]
// (the last repeats; "FAIL" exits 1 with "gh: auth failed" on stderr, "NOJSON" prints "not json"), and a fake clock.
// It returns the file the ship command's HORDE_PR_HEAD goes to when lagLine is the ship command.
func shipLagSeq(t *testing.T, mainDir string, cross bool, ref string, seq ...string) (seen string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, mainDir, "init", "-q", "--bare", origin)
	testkit.Git(t, mainDir, "remote", "add", "origin", origin)
	testkit.Git(t, mainDir, "push", "-q", "origin", "HEAD:refs/heads/pr-branch")
	scratch := t.TempDir()
	bin := filepath.Join(scratch, "bin")
	os.Mkdir(bin, 0o755)
	script := "#!/bin/sh\n" + ghHintSh + "n=$(cat " + scratch + "/n 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + scratch + "/n\ncase $n in\n"
	for i, oid := range seq {
		pat := strconv.Itoa(i + 1)
		if i == len(seq)-1 {
			pat = "*"
		}
		switch oid {
		case "FAIL":
			script += pat + ") echo 'gh: auth failed' >&2; echo 'more' >&2; exit 1;;\n"
		case "NOJSON":
			script += pat + ") echo 'not json';;\n"
		default:
			script += pat + ") echo '{\"headRefOid\":\"" + oid + "\",\"headRefName\":\"" + ref + "\",\"isCrossRepository\":" + strconv.FormatBool(cross) + "}';;\n"
		}
	}
	testkit.Write(t, filepath.Join(bin, "gh"), script+"esac\n")
	os.Chmod(filepath.Join(bin, "gh"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_HINT", ghHint)
	ship.PrHead = realPRHead
	lagClock = time.Unix(1_000_000, 0)
	oldSleep, oldNow, oldHead := ship.ShipSleep, ship.ShipNow, ship.PrHead
	ship.ShipSleep = func(d time.Duration) { lagClock = lagClock.Add(d) }
	ship.ShipNow = func() time.Time { return lagClock }
	t.Cleanup(func() { ship.ShipSleep, ship.ShipNow, ship.PrHead = oldSleep, oldNow, oldHead })
	return filepath.Join(scratch, "seen")
}

func lagLine(seen string) string { return shipLabel + "echo $HORDE_PR_HEAD > " + seen + "; echo DONE" }

func wantCaughtUp(t *testing.T, code int, out, path, seen, head string, wantSeconds float64) {
	t.Helper()
	if code != 0 || strings.Count(out, "waiting for GitHub to show the pushed head "+head+" on pr:#7") != 1 {
		t.Fatalf("%d %s", code, out)
	}
	if got := strings.TrimSpace(testkit.Read(t, seen)); got != head {
		t.Errorf("HORDE_PR_HEAD %s", got)
	}
	m := readShip(t, path)
	w, _ := m["waited"].(map[string]any)
	if m["pr_head"] != head || w == nil || w["caught_up"] != true || w["pushed"] != head || w["seconds"] != wantSeconds {
		t.Errorf("%v", m)
	}
}

func TestShipWaitsForGitHubToShowThePushedHead(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	mainDir, taskDir, head := shipFixture(t, lagLine(seen))
	shipLag(t, mainDir, head, 2, false, "pr-branch")
	code, out := horde(t, "ship", taskDir, "7")
	wantCaughtUp(t, code, out, filepath.Join(taskDir, "ship.json"), seen, head, 6)
}

func TestShipWaitsOnTheDirtyPath(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	mainDir, taskDir, head := shipFixture(t, lagLine(seen))
	taskMode(t, taskDir, "subagent")
	stopCheckWith(t, taskDir, `"head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "dirty": true`)
	shipLag(t, mainDir, head, 2, false, "pr-branch")
	code, out := horde(t, "ship", taskDir, "7")
	wantCaughtUp(t, code, out, filepath.Join(taskDir, "ship.json"), seen, head, 6)
}

func TestShipWaitsWithNoTask(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	mainDir, taskDir, head := shipFixture(t, lagLine(seen))
	os.Remove(filepath.Join(taskDir, "stop-check.json"))
	shipLag(t, mainDir, head, 2, false, "pr-branch")
	t.Chdir(mainDir)
	code, out := horde(t, "ship", "--no-task", "7")
	wantCaughtUp(t, code, out, filepath.Join(mainDir, ".horde", "ships", "7.json"), seen, head, 6)
}

func TestShipRefusesWhenGitHubNeverCatchesUp(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	mainDir, taskDir, head := shipFixture(t, lagLine(seen))
	_, old := shipLag(t, mainDir, head, 1000, false, "pr-branch")
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "GitHub still shows "+old+" on pr:#7 after 30 s but the pushed branch is at "+head+"; run horde ship again") {
		t.Errorf("%d %s", code, out)
	}
	for _, f := range []string{seen, filepath.Join(taskDir, "ship.json")} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s exists", f)
		}
	}
}

// No wait: today's rules apply to whatever GitHub shows.
func TestShipDoesNotWaitWhenLsRemoteCannotTell(t *testing.T) {
	for _, name := range []string{"cross-repository", "branch absent", "ls-remote fails"} {
		t.Run(name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "seen")
			mainDir, taskDir, head := shipFixture(t, lagLine(seen))
			cross, ref := name == "cross-repository", "pr-branch"
			if name == "branch absent" {
				ref = "no-such-branch"
			}
			shipLag(t, mainDir, head, 1000, cross, ref)
			if name == "ls-remote fails" {
				testkit.Git(t, mainDir, "remote", "set-url", "origin", "/nonexistent/origin.git")
			}
			code, out := horde(t, "ship", taskDir, "7")
			if code != 1 || strings.Contains(out, "waiting") || !strings.Contains(out, "claim completion again") {
				t.Errorf("%d %s", code, out)
			}
			// only an unreadable origin is worth a note; an absent branch and a cross-repository PR stay silent
			if noted := strings.Contains(out, "note: could not read origin's branch pr-branch (git ls-remote"); noted != (name == "ls-remote fails") {
				t.Errorf("note %v: %s", noted, out)
			}
		})
	}
}

func TestShipNoWaitWhenGitHubShowsThePushedHead(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	mainDir, taskDir, head := shipFixture(t, lagLine(seen))
	shipLag(t, mainDir, head, 0, false, "pr-branch")
	code, out := horde(t, "ship", taskDir, "7")
	if code != 0 || strings.Contains(out, "waiting") {
		t.Fatalf("%d %s", code, out)
	}
	if m := readShip(t, filepath.Join(taskDir, "ship.json")); m["waited"] != nil || m["pr_head"] != head {
		t.Errorf("%v", m)
	}
}

func TestShipStopsWaitingWhenASecondPushMovesTheHead(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	mainDir, taskDir, head := shipFixture(t, lagLine(seen))
	newer := strings.Repeat("c", 40)
	shipLagSeq(t, mainDir, false, "pr-branch", strings.Repeat("a", 40), newer)
	code, out := horde(t, "ship", taskDir, "7")
	// today's rules decide on the newer head: it is not the accepted one
	if code != 1 || strings.Contains(out, "GitHub still shows") || !strings.Contains(out, newer) || !strings.Contains(out, head) {
		t.Errorf("%d %s", code, out)
	}
}

func TestShipRefusalCarriesTheLastRereadError(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	old := strings.Repeat("a", 40)
	shipLagSeq(t, mainDir, false, "pr-branch", old, "FAIL")
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "GitHub still shows "+old) || !strings.Contains(out, "last re-read failed") || !strings.Contains(out, "gh: auth failed") {
		t.Errorf("%d %s (head %s)", code, out, head)
	}
}

// Every re-read gets min(10 s, time left) and the whole wait ends by 30 s after the first read, even when each call uses its whole timeout.
func TestShipWaitDeadlineCountsFromTheFirstReadAndBoundsEachCall(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	shipLagSeq(t, mainDir, false, "pr-branch", head)
	start := lagClock
	var timeouts []time.Duration
	ship.PrHead = func(_ string, _ int, to time.Duration) (ship.PrInfo, error) {
		if len(timeouts) > 0 {
			lagClock = lagClock.Add(to) // the call runs into its timeout
		}
		timeouts = append(timeouts, to)
		return ship.PrInfo{Oid: strings.Repeat("a", 40), Ref: "pr-branch"}, nil
	}
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "GitHub still shows") {
		t.Fatalf("%d %s", code, out)
	}
	if el := lagClock.Sub(start); el > 30*time.Second {
		t.Errorf("waited %v", el)
	}
	for _, to := range timeouts {
		if to <= 0 || to > 10*time.Second {
			t.Errorf("timeouts %v", timeouts)
		}
	}
	if timeouts[len(timeouts)-1] >= 10*time.Second {
		t.Errorf("last call not shortened: %v", timeouts)
	}
}

func TestShipPushedHeadTakesTheExactRef(t *testing.T) {
	mainDir, _, head := shipFixture(t, shipLabel+"echo DONE")
	shipLagSeq(t, mainDir, false, "pr-branch", head)
	other := commitFiles(t, mainDir, map[string]string{"o.txt": "o\n"}, "other")
	testkit.Git(t, mainDir, "push", "-q", "origin", other+":refs/heads/x/refs/heads/pr-branch")
	if got := ship.PushedHead(mainDir, "pr-branch", io.Discard); got != head {
		t.Errorf("got %s want %s (other %s)", got, head, other)
	}
	if got := ship.PushedHead(mainDir, "absent", io.Discard); got != "" {
		t.Errorf("absent: %s", got)
	}
}

func TestShipUnknownHeadShowsGhStderr(t *testing.T) {
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	shipLagSeq(t, mainDir, false, "pr-branch", "FAIL")
	code, out := horde(t, "ship", taskDir, "7")
	if code != 3 || !strings.Contains(out, "unknown") || !strings.Contains(out, "gh: auth failed") {
		t.Errorf("%d %s", code, out)
	}
}

// Instant re-reads still run until the deadline, and the refusal states the elapsed seconds.
func TestShipRefusalStatesTheElapsedSeconds(t *testing.T) {
	mainDir, taskDir, head := shipFixture(t, shipLabel+"echo DONE")
	shipLagSeq(t, mainDir, false, "pr-branch", head)
	reads := 0
	ship.PrHead = func(string, int, time.Duration) (ship.PrInfo, error) {
		reads++
		return ship.PrInfo{Oid: strings.Repeat("a", 40), Ref: "pr-branch"}, nil
	}
	code, out := horde(t, "ship", taskDir, "7")
	if code != 1 || !strings.Contains(out, "after 30 s but the pushed branch is at "+head) || reads != 10 {
		t.Errorf("%d reads %d: %s", code, reads, out)
	}
}

// memoryNote writes note into the Claude memory directory of mainDir's project and returns its path. The config
// directory is the test's own.
func memoryNote(t *testing.T, mainDir, name, note string) string {
	t.Helper()
	cfg := os.Getenv("CLAUDE_CONFIG_DIR")
	dir := filepath.Join(cfg, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(mainDir, "-"), "memory")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	testkit.Write(t, p, note)
	return p
}

const openHeader = "done: still called open in:\n"

func TestShipNamesRecordsStillCallingTheTicketOpen(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	mainDir, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	brief := filepath.Join(taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "\n", "\nTicket: t:#26     Lead session: l\n", 1))
	note := memoryNote(t, mainDir, "note.md", "- t:#26 is open\n- t:#266 is open\n")
	gone := filepath.Join(filepath.Dir(note), "gone.md")
	if err := os.Symlink(filepath.Join(t.TempDir(), "nowhere"), gone); err != nil {
		t.Fatal(err)
	}
	horde := filepath.Join(mainDir, ".horde")
	testkit.Write(t, filepath.Join(horde, "notes.md"), "x\npr:#7 Not Started yet\n")
	for _, skipped := range []string{"HORDE.md", "brief-template.md"} {
		testkit.Write(t, filepath.Join(horde, skipped), "t:#26 is open\n")
	}

	code, out := runHorde(t, "ship", taskDir, "7")
	if code != 0 || lastOf(out.stdout) != "DONE" {
		t.Fatalf("%d %s%s", code, out.stdout, out.stderr)
	}
	want := openHeader + "  " + note + ":1: - t:#26 is open\n  " + filepath.Join(horde, "notes.md") + ":2: pr:#7 Not Started yet\nDONE\n"
	if !strings.HasSuffix(out.stdout, want) {
		t.Errorf("stdout:\n%s\nwant the end:\n%s", out.stdout, want)
	}
	if strings.Count(out.stderr, "warning") != 1 || !strings.Contains(out.stderr, gone) {
		t.Errorf("want one warning naming %s:\n%s", gone, out.stderr)
	}

	// without a task there is no ticket: the pull request alone
	t.Chdir(mainDir)
	code, out = runHorde(t, "ship", "--no-task", "7")
	want = openHeader + "  " + filepath.Join(horde, "notes.md") + ":2: pr:#7 Not Started yet\nDONE\n"
	if code != 0 || !strings.HasSuffix(out.stdout, want) || strings.Contains(out.stdout, "t:#26") {
		t.Errorf("%d\n%s", code, out.stdout)
	}

	// a ship that did not end DONE names nothing
	testkit.Write(t, filepath.Join(horde, "profile.md"), shipLabel+"echo no\n")
	if _, out = runHorde(t, "ship", taskDir, "7"); strings.Contains(out.stdout, openHeader) {
		t.Errorf("a failed ship:\n%s", out.stdout)
	}
}

// runHorde is horde with the two streams apart.
func runHorde(t *testing.T, args ...string) (int, struct{ stdout, stderr string }) {
	t.Helper()
	var out, errb strings.Builder
	code := run(args, &out, &errb)
	return code, struct{ stdout, stderr string }{out.String(), errb.String()}
}

func TestShipMergeNamesRecordsStillCallingTheTicketOpen(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	r := newDoneRig(t)
	brief := filepath.Join(r.task, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Ticket: none", "Ticket: t:#26", 1))
	note := memoryNote(t, r.main, "note.md", "t:#26 waiting\n")
	code, out := r.shipLocal("merge")
	if code != 0 || !strings.HasSuffix(out, openHeader+"  "+note+":1: t:#26 waiting\nDONE\n") || strings.Count(out, openHeader) != 1 {
		t.Errorf("%d\n%s", code, out)
	}
}

func TestShipCommandAtColumnZeroOnly(t *testing.T) {
	mainDir, _ := testkit.TaskFixture(t)
	profile := filepath.Join(mainDir, ".horde", "profile.md")
	// What ship runs through sh -c is read at column 0 only.
	testkit.Write(t, profile, "  Ship command: echo x\n- Ship command: echo y\nShip command: make ship\n")
	if got := ship.ShipCommand(profile); got != "make ship" {
		t.Errorf("ship command %q", got)
	}
}
