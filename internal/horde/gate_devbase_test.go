package horde

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/testkit"
)

// Feedback fb-799802c2db: with dev-review-gate recorded on the head the gate runs the base check before it hands the
// task to the lead, and sends the merge round itself on a conflict.

// devReviewed takes a dev-review-gate rig past the risk phase and records the lead's dev-review-gate review on the head.
func (r *gateRig) devReviewed() {
	r.t.Helper()
	r.answered()
	if code, out := horde(r.t, "review", r.taskDir, "dev-review-gate", testkit.ReviewFile(r.t, "No findings.\nVerdict: ship")); code != 0 {
		r.t.Fatalf("review: %d %s", code, out)
	}
}

const devLead = "gate: lead decides (the brief names dev-review-gate: its findings go back through you"

func TestGateDevReviewMergeRoundOnConflict(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.origin("b.txt", "theirs\n") // the head adds b.txt too
	r.devReviewed()
	if code, out, last := r.gate(); code != 0 || last != devMergeLine(r) {
		t.Fatalf("%d %s", code, out)
	}
	r.mergeRound("1")
}

// devMergeLine is the last line of a merge round sent in the dev-review-gate path: what the lead still owns.
func devMergeLine(r *gateRig) string {
	return "gate: merge round 1 sent (conflict with origin/main); the dev-review-gate findings of " + r.headSHA[:7] + ", if any, are still yours to send"
}

func TestGateDevReviewNoConflictCallsLead(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.origin("c.txt", "c\n")
	r.devReviewed()
	code, out, last := r.gate()
	if code != 3 || !strings.HasPrefix(last, devLead) || strings.Contains(last, "base check") {
		t.Fatalf("%d %s", code, out)
	}
	if names, _ := filepath.Glob(filepath.Join(r.taskDir, "fix-round-*.md")); len(names) != 0 {
		t.Errorf("a round was written for a base that merges cleanly: %v", names)
	}
}

// A base check that cannot run is named on the lead line, never a silent pass.
func TestGateDevReviewBaseCheckFails(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.origin("", "")
	testkit.Git(t, r.mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	r.devReviewed()
	code, out, last := r.gate()
	if code != 3 || !strings.HasPrefix(last, devLead) || !strings.Contains(last, "; base check: git fetch origin main failed") {
		t.Fatalf("%d %s", code, out)
	}
}

// Mode subagent: a conflict is the lead line the other kinds give for it.
func TestGateDevReviewSubagentConflict(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("subagent", pkgDev)
	r.origin("b.txt", "theirs\n")
	if code, out, _ := r.gate(); code != 2 {
		t.Fatalf("risk: %d %s", code, out)
	}
	if code, out, _ := r.gate("--risk-delivered"); code != 0 {
		t.Fatalf("risk delivered: %d %s", code, out)
	}
	r.claim(2e9)
	if code, out := horde(t, "review", r.taskDir, "dev-review-gate", testkit.ReviewFile(t, "No findings.\nVerdict: ship")); code != 0 {
		t.Fatalf("review: %d %s", code, out)
	}
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (Mode: subagent: origin/main conflicts with the head in b.txt;") {
		t.Fatalf("%d %s", code, out)
	}
}

// Risk check: with another kind beside dev-review-gate, a conflict never sends a merge round past that kind's
// findings: the lead gets them and the conflict on one line.
func TestGateDevReviewConflictKeepsOtherFindings(t *testing.T) {
	r := newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (dev-review-gate + fresh reviewer)")
	r.origin("b.txt", "theirs\n")
	r.answered()
	if code, out, _ := r.gate(); code != 2 {
		t.Fatalf("reviewer: %d %s", code, out)
	}
	if code, out := horde(t, "review", r.taskDir, "dev-review-gate", testkit.ReviewFile(t, "No findings.\nVerdict: ship")); code != 0 {
		t.Fatalf("review: %d %s", code, out)
	}
	code, out, last := r.gate()
	if code != 3 || !strings.HasPrefix(last, devLead) || !strings.HasSuffix(last, "; base check: origin/main conflicts with the head in b.txt)") {
		t.Fatalf("%d %s", code, out)
	}
	if names, _ := filepath.Glob(filepath.Join(r.taskDir, "fix-round-*.md")); len(names) != 0 {
		t.Errorf("a round was written past the reviewer's findings: %v", names)
	}
}

// Reviewer F1 of e61894c, fix round 2: only a dev-review-gate report in the strict format with findings holds back the
// merge round; the workflow's own form (off the format) and a strict clean one let it go out, with a note to the lead.
func TestGateDevReviewConflictByDevReport(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		held bool
	}{
		"strict with findings": {gateReviewAnswer, true},
		"workflow prose":       {"## dev-review-gate\nAll reviewers agree; nothing confirmed.\nTests green.", false},
		"strict clean":         {"No findings.\nVerdict: ship", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, testkit.GateClean)
			r.setBrief("session", pkgDev)
			r.origin("b.txt", "theirs\n")
			r.answered()
			if code, out := horde(t, "review", r.taskDir, "dev-review-gate", testkit.ReviewFile(t, c.text)); code != 0 {
				t.Fatalf("review: %d %s", code, out)
			}
			code, out, last := r.gate()
			names, _ := filepath.Glob(filepath.Join(r.taskDir, "fix-round-*.md"))
			if !c.held {
				if code != 0 || last != devMergeLine(r) {
					t.Fatalf("%d %s", code, out)
				}
				r.mergeRound("1")
				return
			}
			if code != 3 || !strings.HasPrefix(last, devLead) || !strings.HasSuffix(last, "; base check: origin/main conflicts with the head in b.txt)") || len(names) != 0 {
				t.Fatalf("%d %s (rounds %v)", code, out, names)
			}
		})
	}
}
