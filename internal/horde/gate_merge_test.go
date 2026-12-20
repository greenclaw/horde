package horde

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// Before a clean verdict the gate merges the head with origin/<base> in memory: a conflict goes to the executor as a
// merge-only round, never to the lead or to horde ship.

// origin gives the rig's repository an origin remote, a bare copy of main; with file set, origin's main gains a commit
// that writes it.
func (r *gateRig) origin(file, content string) {
	r.t.Helper()
	bare := filepath.Join(r.t.TempDir(), "origin.git")
	testkit.Git(r.t, r.mainDir, "clone", "-q", "--bare", r.mainDir, bare)
	testkit.Git(r.t, r.mainDir, "remote", "add", "origin", bare)
	if file == "" {
		return
	}
	clone := filepath.Join(r.t.TempDir(), "c")
	testkit.Git(r.t, r.mainDir, "clone", "-q", "-b", "main", bare, clone)
	testkit.Write(r.t, filepath.Join(clone, file), content)
	testkit.Git(r.t, clone, "add", file)
	testkit.Git(r.t, clone, "commit", "-q", "-m", "base moved")
	testkit.Git(r.t, clone, "push", "-q", "origin", "HEAD:main")
}

var mergeLineRe = regexp.MustCompile(`(?m)^- \[merge\] origin/main moved and conflicts with your head ([0-9a-f]+) in: (.*)\. Merge origin/main, `)

// mergeRound checks fix-round-<n>.md: one labelled line, the [merge] one, naming the head and b.txt; and it was sent.
func (r *gateRig) mergeRound(n string) {
	r.t.Helper()
	text := testkit.Read(r.t, filepath.Join(r.taskDir, "fix-round-"+n+".md"))
	m := mergeLineRe.FindStringSubmatch(text)
	if m == nil || !strings.HasPrefix(r.headSHA, m[1]) || m[2] != "b.txt" || strings.Count(text, "\n- [") != 1 {
		r.t.Fatalf("fix-round-%s.md: %q", n, text)
	}
	if !strings.HasSuffix(testkit.Read(r.t, filepath.Join(r.fake, "sent.txt")), text) {
		r.t.Errorf("fix-round-%s.md was not sent", n)
	}
}

// Only the header names the branch: a later "Base: <branch> @ <sha>" in the prose does not.
func TestGateBaseBranchOnlyFromHeader(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.answered()
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA, "Base: main", 1)+"\n## Context\nBase: x @ "+r.baseSHA+"\n")
	if code, out, last := r.gate(); code != 3 || !strings.Contains(last, "names no branch") {
		t.Fatalf("%d %s", code, out)
	}
}

// A "Base:" in the title is not the base line: the branch comes from the header form, branch @ sha.
func TestGateBaseBranchIgnoresTitleText(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "# Task SD-1: test", "# Task SD-1: tests on Base: a detached worktree", 1))
	r.origin("b.txt", "theirs\n")
	r.answered()
	code, out, last := r.gate()
	if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || strings.Contains(out, "couldn't find remote ref") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestGateMergeRoundOnConflict(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.origin("b.txt", "theirs\n") // the head adds b.txt too
	r.answered()
	code, out, last := r.gate()
	if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("%d %s\nhorde.log: %s", code, out, r.shipLog())
	}
	r.mergeRound("1")
}

func TestGateShipsOverMovedBase(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.origin("c.txt", "c\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-1.md")); err == nil {
		t.Error("a round was written for a base that merges cleanly")
	}
}

// A fetch that fails is never a pass, whether or not the gate would ship.
func TestGateBaseFetchFailsCallsLead(t *testing.T) {
	for name, lines := range map[string]string{"ship by gate on": shipOn, "off": "Ship command: make ship\nShip by gate: off\n"} {
		t.Run(name, func(t *testing.T) {
			r := newShipGateRig(t, lines)
			r.origin("", "")
			testkit.Git(t, r.mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
			r.answered()
			code, out, last := r.gate()
			if code != 3 || !strings.HasPrefix(last, "gate: lead decides (base check: git fetch origin main failed") || r.shipLog() != "" {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

// An unsent round of the other kind on the same head is neither sent as this run's round nor rewritten.
func TestGateUnsentRoundOfTheOtherKind(t *testing.T) {
	for name, c := range map[string]struct{ first, then, want string }{
		"review round, then clean and a conflict": {gateReviewAnswer, testkit.GateClean, "the base now conflicts with the head"},
		"merge round, then findings":              {testkit.GateClean, gateReviewAnswer, "the reviews now have findings"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, c.first)
			r.origin("b.txt", "theirs\n")
			r.answered()
			r.delivery(`{"state":"failed","reason":"composer gone"}`)
			if code, out, _ := r.gate(); code != 2 {
				t.Fatalf("%d %s", code, out)
			}
			fix := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md"))
			r.delivery(`{"state":"landed"}`)
			for _, kind := range []string{"reviewer", "silent-failure"} { // the lead records a later review of the head
				if _, err := gate.RecordReview(r.taskDir, kind, testkit.ReviewFile(t, c.then), r.headSHA, &strings.Builder{}); err != nil {
					t.Fatal(err)
				}
			}
			sent := len(r.sends())
			code, out, last := r.gate()
			if code != 3 || last != "gate: lead decides (fix-round-1.md was never delivered and "+c.want+": remove it, then run horde gate again)" || len(r.sends()) != sent {
				t.Fatalf("%d %s", code, out)
			}
			if testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")) != fix {
				t.Error("the round was rewritten")
			}
		})
	}
}

// Package review none with Ship by gate on ships as a clean review does, after the same base check.
func TestGateNoReviewShipsByGate(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.setBrief("session", "none")
	r.origin("c.txt", "c\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" || len(r.runs()) != 0 {
		t.Fatalf("%d %s", code, out)
	}

	r = newShipGateRig(t, shipOn)
	r.setBrief("session", "none")
	r.origin("b.txt", "theirs\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("conflict: %d %s", code, out)
	}
	r.mergeRound("1")
}

// A merge-only round needs no decision file, whatever its number.
func TestGateMergeRoundThreeNeedsNoDecision(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.origin("b.txt", "theirs\n")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" {
		t.Fatalf("round 1: %d %s", code, out)
	}
	r.shiftSends(time.Minute)
	r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(2 * time.Minute)
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 2 sent (4 findings)" {
		t.Fatalf("round 2: %d %s", code, out)
	}
	r.shiftSends(time.Minute)
	r.commitInWorktree("d.txt", "d\n", "fix: d")
	r.claim(3 * time.Minute)
	r.answerAs("reviewer", testkit.GateClean)
	r.answerAs("silent-failure", testkit.GateClean)
	if code, out, last := r.gate(); code != 0 || last != "gate: merge round 3 sent (conflict with origin/main)" {
		t.Fatalf("round 3: %d %s", code, out)
	}
	r.mergeRound("3")
	if _, err := os.Stat(filepath.Join(r.taskDir, "decision-round-3.md")); err == nil {
		t.Error("a decision file appeared")
	}
}

// Without an origin remote (Ship command: merge) the base is the local branch the merge goes into.
func TestGateMergeRoundWithoutOrigin(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	testkit.Write(t, filepath.Join(r.mainDir, "b.txt"), "theirs\n")
	testkit.Git(t, r.mainDir, "add", "b.txt")
	testkit.Git(t, r.mainDir, "commit", "-q", "-m", "base moved")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: merge round 1 sent (conflict with main)" {
		t.Fatalf("%d %s", code, out)
	}
	if text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")); !strings.Contains(text, "\n- [merge] main moved and conflicts with your head "+r.headSHA+" in: b.txt. Merge main, ") {
		t.Fatalf("%q", text)
	}
}

// Mode subagent: the lead sends the merge round; a Base line without a branch: the lead fixes the brief.
func TestGateBaseCheckLeadCalls(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("subagent", testkit.PkgSpecS)
	r.origin("b.txt", "theirs\n")
	if code, out, _ := r.gate(); code != 2 {
		t.Fatalf("risk: %d %s", code, out)
	}
	if code, out, _ := r.gate("--risk-delivered"); code != 0 {
		t.Fatalf("risk delivered: %d %s", code, out)
	}
	r.claim(2 * time.Second)
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (Mode: subagent: origin/main conflicts with the head in b.txt;") {
		t.Fatalf("subagent: %d %s", code, out)
	}

	r = newGateRig(t, testkit.GateClean)
	r.answered()
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @", "Base: @", 1))
	if code, out, last := r.gate(); code != 3 || last != "gate: lead decides (base check: the brief's Base line names no branch; write it as Base: <branch> @ <sha>)" {
		t.Fatalf("no branch: %d %s", code, out)
	}
}
