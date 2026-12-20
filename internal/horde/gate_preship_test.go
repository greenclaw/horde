package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// Lead checks before ship: a clean gate stops for each check until the lead records a pass on the head, then ships.

const leadChecksOn = shipOn + "Lead checks before ship: smoke, docs\n"

// record runs horde gate --record check pass|fail with notes and returns its exit code and output.
func (r *gateRig) record(check, result, notes string) (int, string) {
	r.t.Helper()
	f := filepath.Join(r.t.TempDir(), check+".md")
	testkit.Write(r.t, f, notes)
	return horde(r.t, "gate", "--record", check, r.taskDir, result, f)
}

func (r *gateRig) mustRecord(check, result, notes string) {
	r.t.Helper()
	if code, out := r.record(check, result, notes); code != 0 || !strings.Contains(out, "gate: recorded "+check+" "+result+" on "+r.headSHA[:7]) {
		r.t.Fatalf("record %s %s: %d %s", check, result, code, out)
	}
}

// smokeBrief is the rig's brief with a Live smoke owner and a Smoke bullet.
func (r *gateRig) smokeBrief(owner, review string) {
	testkit.Write(r.t, filepath.Join(r.taskDir, "brief.md"), "# Task SD-1: test\nBase: main @ "+r.baseSHA+
		"\n\n## Run config\nMode: session\nMethodology: dev\n\n## Stage owners\nImplement: executor\nPackage review:     "+review+
		"\nLive smoke:         "+owner+"\n\n## Done when\n- Behaviour: it works\n- Smoke: open /orders on the db copy\n")
}

func TestGateLeadChecksStopThenShip(t *testing.T) {
	r := newShipGateRig(t, leadChecksOn)
	r.answered()
	code, out, last := r.gate()
	want := "gate: lead decides (lead check smoke on " + r.headSHA[:7] + ": no result recorded; run it, then horde gate --record smoke " + r.taskDir + " pass|fail <notes file>)"
	if code != 3 || last != want || r.shipLog() != "" {
		t.Fatalf("no record: %d %s", code, out)
	}
	r.mustRecord("smoke", "pass", "orders open\n")
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check docs on ") || r.shipLog() != "" {
		t.Fatalf("docs missing: %d %s", code, out)
	}
	r.mustRecord("docs", "pass", "docs match\n")
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("all passed: %d %s", code, out)
	}
}

// Ship by gate off: the same stops, then the clean line instead of the ship.
func TestGateLeadChecksShipByGateOff(t *testing.T) {
	r := newShipGateRig(t, "Ship command: make ship\nLead checks before ship: docs\n")
	r.answered()
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check docs on ") {
		t.Fatalf("%d %s", code, out)
	}
	r.mustRecord("docs", "pass", "ok\n")
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
}

// A record on an older head does not count; the lead call says so.
func TestGateLeadCheckOldHead(t *testing.T) {
	r := newShipGateRig(t, shipOn+"Lead checks before ship: docs\n")
	r.answered()
	if err := os.MkdirAll(filepath.Join(r.taskDir, "preship"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(r.taskDir, "preship", "docs.json"), testkit.JsonLine(t, gate.PreshipRecord{Check: "docs", Result: "pass", Head: r.baseSHA}))
	if code, out, last := r.gate(); code != 3 || !strings.Contains(last, "lead check docs on "+r.headSHA[:7]+": its pass record is on "+r.baseSHA[:7]+", not the head;") || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
}

// A fail on the head goes to the executor as a fix round of the lead's notes, never to horde ship.
func TestGateLeadCheckFailSendsRound(t *testing.T) {
	r := newShipGateRig(t, leadChecksOn)
	r.answered()
	r.mustRecord("smoke", "fail", "500 on /orders\nstack: nil map\n")
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (1 findings)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md"))
	if !strings.HasPrefix(text, "# Fix round 1: a failed lead check on "+r.headSHA[:7]) || !strings.HasSuffix(text, "\n- [smoke] 500 on /orders\n  stack: nil map\n") || strings.Contains(text, "reviews") {
		t.Fatalf("%q", text)
	}
	if !strings.HasSuffix(testkit.Read(t, filepath.Join(r.fake, "sent.txt")), text) {
		t.Error("the round was not sent")
	}
}

// A fail goes out even when an earlier check has no record: the head will change, so that check would be wasted on it.
func TestGateLeadCheckFailBeforeMissingCheck(t *testing.T) {
	r := newShipGateRig(t, leadChecksOn)
	r.answered()
	r.mustRecord("docs", "fail", "README names a removed flag\n")
	code, out, last := r.gate()
	if code != 0 || last != "gate: fix round 1 sent (1 findings)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	if text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")); !strings.HasSuffix(text, "\n- [docs] README names a removed flag\n") {
		t.Fatalf("%q", text)
	}
}

// A base that conflicts gets the merge round first: no lead check is spent on a head that will change.
func TestGateLeadChecksAfterMergeRound(t *testing.T) {
	r := newShipGateRig(t, leadChecksOn)
	r.origin("b.txt", "theirs\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	r.mergeRound("1")
}

// Package review none, Ship by gate off: a task with lead checks takes the same steps; a Live smoke owner "lead before
// ship" adds smoke without the profile key, and the lead call names the brief's Smoke line.
func TestGateLeadSmokeNoReview(t *testing.T) {
	r := newShipGateRig(t, "Ship command: make ship\n")
	r.smokeBrief("lead before ship", "none")
	r.answered()
	code, out, last := r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check smoke on ") || !strings.Contains(last, "; Smoke: open /orders on the db copy; run it") || len(r.runs()) != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := r.record("docs", "pass", "x\n"); code != 1 || !strings.Contains(out, "\"docs\" is not a lead check of this task (its lead checks: smoke;") {
		t.Fatalf("unknown check: %d %s", code, out)
	}
	r.mustRecord("smoke", "pass", "ok\n")
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
		t.Fatalf("%d %s", code, out)
	}

	r = newShipGateRig(t, "Ship command: make ship\n") // no lead check: today's line, no base check
	r.setBrief("session", "none")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: no review required by the brief" {
		t.Fatalf("no lead check: %d %s", code, out)
	}
}

func TestGateRecordRefusals(t *testing.T) {
	r := newShipGateRig(t, leadChecksOn)
	if code, out := horde(t, "gate", "--record", "smoke", r.taskDir, "pass", filepath.Join(t.TempDir(), "gone.md")); code != 1 || !strings.Contains(out, "no notes file ") {
		t.Errorf("missing file: %d %s", code, out)
	}
	if code, out := r.record("lint", "pass", "x"); code != 1 || !strings.Contains(out, "its lead checks: smoke, docs;") {
		t.Errorf("unknown check: %d %s", code, out)
	}
	if code, out := r.record("smoke", "maybe", "x"); code != 64 || !strings.Contains(out, "usage: horde gate --record") {
		t.Errorf("bad result: %d %s", code, out)
	}
	r.commitInWorktree("c.txt", "c\n", "moved")
	if code, out := r.record("smoke", "pass", "x"); code != 1 || !strings.Contains(out, "is not at the claimed head") {
		t.Errorf("moved tree: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "preship")); err == nil {
		t.Error("a refused record wrote preship/")
	}
}

// horde ship gives the ship command the task dir and the accepted head.
func TestShipCommandSeesTaskDirAndHead(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo task=$HORDE_TASK_DIR head=$HORDE_HEAD; echo DONE")
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 || !strings.Contains(out, "task="+taskDir+" head="+head+"\n") {
		t.Fatalf("%d %s", code, out)
	}
}
