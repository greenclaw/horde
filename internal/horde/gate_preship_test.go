package horde

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// Lead checks before ship: a clean gate stops for each check until the lead records a pass on the head, then ships.

const leadChecksOn = shipOn + "Lead checks before ship: smoke, docs\n"

// record runs horde gate --record check pass|fail with notes, for a check begun on the tree's HEAD, and returns its exit
// code and output.
func (r *gateRig) record(check, result, notes string) (int, string) {
	r.t.Helper()
	return r.recordFrom(check, result, notes, "--started", r.treeHead())
}

// recordFrom is record with the caller's own last arguments.
func (r *gateRig) recordFrom(check, result, notes string, started ...string) (int, string) {
	r.t.Helper()
	f := filepath.Join(r.t.TempDir(), check+".md")
	testkit.Write(r.t, f, notes)
	return horde(r.t, append([]string{"gate", "--record", check, r.taskDir, result, f}, started...)...)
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
	want := "gate: lead decides (lead check smoke on " + r.headSHA[:7] + ": no result recorded; run it (--started is true only for a run begun after this line on that head: repeat an earlier or a refused run), then horde gate --record smoke " + r.taskDir + " pass|fail <notes file> --started " + r.headSHA[:7] + ")"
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
	if got := testkit.ReadMailTexts(t, os.Getenv("HORDE_HOME"), "sess-1"); !strings.HasSuffix(got, text) {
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
	if code, out := horde(t, "gate", "--record", "smoke", r.taskDir, "pass", filepath.Join(t.TempDir(), "gone.md"), "--started", r.headSHA); code != 1 || !strings.Contains(out, "no notes file ") {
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

// A ship command that takes a lead check's record by HORDE_HEAD finds a pass the later docs commits carried, also when no
// gate ran on the new claim (a dev-review-gate task, a ship by hand); a pass before a code commit it does not find.
func TestShipMovesACarriedLeadCheck(t *testing.T) {
	for file, want := range map[string]int{"docs/a.md": 0, "c.go": 1} {
		t.Run(file, func(t *testing.T) {
			mainDir, taskDir, made := shipFixture(t, shipLabel+`grep -q "\"head\": \"$HORDE_HEAD\"" "$HORDE_TASK_DIR/preship/smoke.json" && echo DONE`+
				"\nPost-accept paths: docs/**\nLead checks before ship: smoke, docs")
			if err := os.MkdirAll(filepath.Join(taskDir, "preship"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, c := range []string{"smoke", "docs"} {
				testkit.Write(t, filepath.Join(taskDir, "preship", c+".json"), testkit.JsonLine(t, gate.PreshipRecord{Check: c, Result: "pass", Head: made}))
			}
			if err := os.MkdirAll(filepath.Join(mainDir, filepath.Dir(file)), 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Write(t, filepath.Join(mainDir, file), "x\n")
			testkit.Git(t, mainDir, "add", file)
			testkit.Git(t, mainDir, "commit", "-q", "-m", file)
			head := testkit.Git(t, mainDir, "rev-parse", "HEAD")
			stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": false`)
			setPRHead(t, head, nil)
			code, out := horde(t, "ship", "--keep", taskDir, "7")
			if code != want {
				t.Fatalf("%d %s", code, out)
			}
			if got := testkit.Read(t, filepath.Join(taskDir, "preship", "smoke.json")); (want == 0) != strings.Contains(got, `"made_on": "`+made+`"`) {
				t.Errorf("smoke.json: %s", got)
			}
			if got := testkit.Read(t, filepath.Join(taskDir, "preship", "docs.json")); !strings.Contains(got, made) || strings.Contains(got, "made_on") {
				t.Errorf("docs.json: %s", got)
			}
		})
	}
}

// An unreadable record does not hold back a later check's pass, and a subagent's claim with uncommitted changes carries none: what
// the lead commits after it was never smoked.
func TestShipCarryOneBadRecordAndDirtyClaim(t *testing.T) {
	for dirty, want := range map[string]int{"false": 0, "true": 1} {
		t.Run("dirty "+dirty, func(t *testing.T) {
			mainDir, taskDir, made := shipFixture(t, shipLabel+`grep -q "\"head\": \"$HORDE_HEAD\"" "$HORDE_TASK_DIR/preship/smoke.json" && echo DONE`+
				"\nPost-accept paths: docs/**\nLead checks before ship: lint, smoke")
			for _, d := range []string{filepath.Join(taskDir, "preship"), filepath.Join(mainDir, "docs")} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Write(t, filepath.Join(taskDir, "preship", "lint.json"), "{")
			testkit.Write(t, filepath.Join(taskDir, "preship", "smoke.json"), testkit.JsonLine(t, gate.PreshipRecord{Check: "smoke", Result: "pass", Head: made}))
			testkit.Write(t, filepath.Join(mainDir, "docs", "a.md"), "x\n")
			testkit.Git(t, mainDir, "add", "docs/a.md")
			testkit.Git(t, mainDir, "commit", "-q", "-m", "docs")
			head := testkit.Git(t, mainDir, "rev-parse", "HEAD")
			taskMode(t, taskDir, "subagent")
			stopCheckWith(t, taskDir, `"head": "`+head+`", "dirty": `+dirty)
			setPRHead(t, head, nil)
			code, out := horde(t, "ship", "--keep", taskDir, "7")
			if code != want || strings.Contains(out, "preship/lint.json") != (want == 0) {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

// horde ship gives the ship command the task dir and the accepted head.
func TestShipCommandSeesTaskDirAndHead(t *testing.T) {
	_, taskDir, head := shipFixture(t, shipLabel+"echo task=$HORDE_TASK_DIR head=$HORDE_HEAD; echo DONE")
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 || !strings.Contains(out, "task="+taskDir+" head="+head+"\n") {
		t.Fatalf("%d %s", code, out)
	}
}

// A pass made on an earlier head counts for the claimed one when the later commits touch only Post-accept paths; the
// record stays as it is until horde ship (TestShipMovesACarriedLeadCheck). Any other change, the check docs and a fail are not carried.
func TestGateLeadCheckCarry(t *testing.T) {
	const post = "Post-accept paths: docs/**\n"
	docs := func(r *gateRig) { r.commitFiles("docs: a", "docs/a.md"); r.commitFiles("docs: b", "docs/b.md") }
	for _, c := range []struct {
		name, check, result, post string
		later                     func(r *gateRig)
		carried                   bool
	}{
		{"docs-only commits", "smoke", "pass", post, docs, true},
		{"code file in the same commit", "smoke", "pass", post, func(r *gateRig) { r.commitFiles("feat: c", "docs/a.md", "c.go") }, false},
		{"merge", "smoke", "pass", post, func(r *gateRig) {
			branch := testkit.Git(r.t, r.worktree, "branch", "--show-current")
			testkit.Git(r.t, r.worktree, "checkout", "-q", "-b", "side", r.baseSHA)
			r.commitFiles("docs: side", "docs/side.md")
			testkit.Git(r.t, r.worktree, "checkout", "-q", branch)
			testkit.Git(r.t, r.worktree, "merge", "-q", "--no-ff", "-m", "merge side", "side")
			r.headSHA = r.treeHead()
		}, false},
		{"rebased head", "smoke", "pass", post, func(r *gateRig) {
			testkit.Git(r.t, r.worktree, "commit", "-q", "--amend", "-m", "feat: b again")
			r.commitFiles("docs: a", "docs/a.md")
		}, false},
		{"the check docs", "docs", "pass", post, docs, false},
		{"a fail", "smoke", "fail", post, docs, false},
		{"no Post-accept paths", "smoke", "pass", "", docs, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newShipGateRig(t, shipOn+"Lead checks before ship: "+c.check+"\n"+c.post)
			r.setBrief("session", "none")
			r.answered()
			made := r.headSHA
			r.mustRecord(c.check, c.result, "notes\n")
			c.later(r)
			r.claim(3 * time.Second)
			code, out, last := r.gate()
			var rec gate.PreshipRecord
			if err := json.Unmarshal([]byte(testkit.Read(t, filepath.Join(r.taskDir, "preship", c.check+".json"))), &rec); err != nil {
				t.Fatal(err)
			}
			line := "lead check smoke: carried over from " + made[:7] + " (later commits touch only Post-accept paths)\n"
			if !c.carried {
				if code != 3 || !strings.Contains(last, "its "+c.result+" record is on "+made[:7]+", not the head;") || strings.Contains(out, "carried over") || r.shipLog() != "" || rec.Head != made {
					t.Fatalf("%d %s\n%+v", code, out, rec)
				}
				return
			}
			if code != 0 || last != "gate: shipped (pr:#7)" || strings.Count(out, line) != 1 || rec.Head != made {
				t.Fatalf("%d %s\n%+v", code, out, rec)
			}
		})
	}
}

// hordeCommit commits name (content: the name) as the lead does, with horde commit --from, and returns the new tip;
// r.headSHA stays the claimed head.
func (r *gateRig) hordeCommit(name string) string {
	r.t.Helper()
	gitIdentity(r.t)
	from := r.t.TempDir()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(from, name)), 0o755); err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(from, name), name+"\n")
	if code, out := horde(r.t, "commit", r.taskDir, "-m", "docs: lead", "--from", from); code != 0 {
		r.t.Fatalf("horde commit: %d %s", code, out)
	}
	return r.treeHead()
}

// The lead's horde commit after the smoke, without a new claim: the pass stays on the claimed head and counts.
func TestGateLeadCheckCarryOverHordeCommit(t *testing.T) {
	r := newShipGateRig(t, shipOn+"Lead checks before ship: smoke\nPost-accept paths: docs/**\n")
	r.setBrief("session", "none")
	r.answered()
	r.mustRecord("smoke", "pass", "ok\n")
	before := testkit.Read(t, filepath.Join(r.taskDir, "preship", "smoke.json"))
	time.Sleep(1100 * time.Millisecond) // the commit lands in a later second than the record
	r.hordeCommit("docs/a.md")
	code, out, _ := r.gate() // on a slow machine the commit is later than the claim, and a note about it follows on stderr
	if code != 0 || !strings.Contains(out, "\ngate: shipped (pr:#7)\n") || !strings.Contains(out, "lead check smoke: carried over from "+r.headSHA[:7]+" (later commits touch only Post-accept paths)\n") {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Read(t, filepath.Join(r.taskDir, "preship", "smoke.json")); got != before {
		t.Errorf("the record on the claimed head changed: %s", got)
	}
}
