package horde

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	if m == nil || !strings.HasPrefix(r.headSHA, m[1]) || m[2] != "b.txt" || strings.Count(text, "\n- [") != 1 || !strings.Contains(text, "rerun every Done-when command") {
		r.t.Fatalf("fix-round-%s.md: %q", n, text)
	}
	if got := testkit.ReadMailTexts(r.t, os.Getenv("HORDE_HOME"), "sess-1"); !strings.Contains(got, text) {
		r.t.Errorf("fix-round-%s.md was not sent (mail=%q)", n, got)
	}
}

// Only the header names the base commit and branch: a later "Base: <branch> @ <sha>" in the prose is not read.
func TestGateBaseBranchOnlyFromHeader(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.answered()
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA, "Base: main", 1)+"\n## Context\nBase: x @ "+r.baseSHA+"\n")
	if code, out, last := r.gate(); code != 1 || !strings.Contains(last, `horde: gate: the brief names no "Base: <branch> @ <commit>"`) {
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

// The merge round's merge brings another file of main too: the task's own patch is unchanged, so the reviews carry over it
// although the reviewed head had two merge bases.
func TestGateReviewsCarryOverTheMergeOfTwoBases(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.stackedOnShipped(true)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != twoBasesSent {
		t.Fatalf("%d %s", code, out)
	}
	r.shiftSends(time.Minute)
	clone := filepath.Join(t.TempDir(), "d")
	testkit.Git(t, r.mainDir, "clone", "-q", "-b", "main", testkit.Git(t, r.mainDir, "remote", "get-url", "origin"), clone)
	testkit.Write(t, filepath.Join(clone, "d.txt"), "d\n")
	testkit.Git(t, clone, "add", "d.txt")
	testkit.Git(t, clone, "commit", "-q", "-m", "main moved again")
	testkit.Git(t, clone, "push", "-q", "origin", "HEAD:main")
	reviewed, runs := r.headSHA, len(r.runs())
	r.mergeBase()
	r.claim(2 * time.Minute)
	code, out, last := r.gate()
	if code != 0 || last != "gate: shipped (pr:#7)" || len(r.runs()) != runs || !strings.Contains(out, fmt.Sprintf(baseCarryLine, "reviewer", reviewed)) {
		t.Fatalf("%d %s", code, out)
	}
}

// stackedOnShipped makes the task what t:#98 describes: cut from a parent branch, with origin's main merged in while the
// parent was still open. With shipped set the parent is then merged into origin's main, so the head and main have two
// merge bases, and git still merges them cleanly.
func (r *gateRig) stackedOnShipped(shipped bool) {
	r.t.Helper()
	gitIdentity(r.t)
	r.origin("c.txt", "c\n")
	testkit.Git(r.t, r.worktree, "reset", "-q", "--hard", r.baseSHA)
	r.commitInWorktree("p.txt", "p\n", "feat: parent")
	testkit.Git(r.t, r.worktree, "push", "-q", "origin", "HEAD:refs/heads/parent")
	r.commitInWorktree("b.txt", "b\n", "feat: b")
	r.mergeBase()
	if shipped {
		clone := filepath.Join(r.t.TempDir(), "p")
		testkit.Git(r.t, r.mainDir, "clone", "-q", "-b", "main", testkit.Git(r.t, r.mainDir, "remote", "get-url", "origin"), clone)
		testkit.Git(r.t, clone, "merge", "-q", "--no-ff", "-m", "merge parent", "origin/parent")
		testkit.Git(r.t, clone, "push", "-q", "origin", "HEAD:main")
	}
	r.claim(0)
}

const twoBasesSent = "gate: merge round 1 sent (2 merge bases with origin/main)"

// GitHub calls a pull request with two merge bases CONFLICTING although git merges it (pr:#362, 2026-12-24): the head
// goes back as a merge round of its own reason, and one merge of the base makes it clean.
func TestGateMergeRoundOnTwoMergeBases(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.stackedOnShipped(true)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != twoBasesSent || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md"))
	if !strings.Contains(text, "\n- [merge] the head "+r.headSHA+" has 2 merge bases with origin/main") || !strings.Contains(text, "Merge origin/main once") ||
		!strings.Contains(text, "no rebase") || !strings.Contains(text, "rerun every Done-when command") || strings.Contains(text, "conflicts with your head") || strings.Count(text, "\n- [") != 1 {
		t.Errorf("%q", text)
	}
	r.shiftSends(time.Minute)
	r.mergeBase()
	r.claim(2 * time.Minute)
	// the merge changes no file: the reviews count for it, recorded again, and no reviewer runs with nothing to read
	runs := len(r.runs())
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" || len(r.runs()) != runs {
		t.Fatalf("after the merge: %d %s", code, out)
	}
	if heads := r.reviews()["reviewer"]; len(heads) != 2 || heads[1] != r.headSHA {
		t.Errorf("recorded on %v, want the merge %s too", heads, r.headSHA)
	}
}

// sameTree commits nothing on the head and claims it.
func (r *gateRig) sameTree(in time.Duration) (old string) {
	r.t.Helper()
	old = r.headSHA
	testkit.Git(r.t, r.worktree, "commit", "-q", "--allow-empty", "-m", "no file changed")
	r.headSHA = testkit.Git(r.t, r.worktree, "rev-parse", "HEAD")
	r.claim(in)
	return old
}

// A head with the files of the reviewed one takes its clean reviews without a run, as rows that keep the range and time of
// the report and name the head it was made on; a changed file is reviewed again.
func TestGateCleanReviewCountsForTheSameTree(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
		t.Fatalf("first review: %d %s", code, out)
	}
	reviews := filepath.Join(r.taskDir, "reviews.jsonl")
	testkit.Write(t, reviews, regexp.MustCompile(`"ts":"[^"]*"`).ReplaceAllString(testkit.Read(t, reviews), `"ts":"2026-01-02T03:04:05Z"`))
	runs := len(r.runs())
	reviewed := r.sameTree(2 * time.Minute)
	code, out, last := r.gate()
	if code != 0 || last != "gate: clean, ready for the lead's ship" || len(r.runs()) != runs {
		t.Fatalf("same tree: %d %s", code, out)
	}
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if !strings.Contains(out, fmt.Sprintf("review %s: the review of %.7s counts for %.7s (the same files)", kind, reviewed, r.headSHA)) {
			t.Errorf("%s not named:\n%s", kind, out)
		}
	}
	rows := strings.Split(strings.TrimSpace(testkit.Read(t, reviews)), "\n")
	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4", len(rows))
	}
	for _, row := range rows[2:] { // the time: the next review is told of every round sent since the report was made
		for _, want := range []string{`"ts":"2026-01-02T03:04:05Z"`, `"head":"` + r.headSHA + `","from":"` + r.baseSHA + `"`, `"made_on":"` + reviewed + `"`} {
			if !strings.Contains(row, want) {
				t.Errorf("no %s in %s", want, row)
			}
		}
	}
	r.commitInWorktree("c.txt", "c\n", "fix: c")
	r.claim(3 * time.Minute)
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || len(r.runs()) != runs+2 {
		t.Fatalf("a changed file: %d %s", code, out)
	}
}

// A merge that drops what the base brought has the reviewed files too, and is not the same: a reviewer reads it.
func TestGateReviewsAMergeThatDropsTheBase(t *testing.T) {
	for name, c := range map[string]struct {
		file string // what main changes: b.txt conflicts with the head, c.txt is new
		side bool   // the merge is made on a branch of the task's, which is then merged
	}{"a conflict kept on its own side": {"b.txt", false}, "a new file dropped": {"c.txt", false}, "on a side branch": {"c.txt", true}} {
		t.Run(name, func(t *testing.T) {
			gitIdentity(t)
			r := newGateRig(t, testkit.GateClean)
			r.origin(c.file, "theirs\n")
			r.answered()
			if code, out, _ := r.gate(); code != 0 {
				t.Fatalf("first review: %d %s", code, out)
			}
			r.shiftSends(time.Minute)
			runs, tree := len(r.runs()), testkit.Git(t, r.worktree, "rev-parse", "HEAD^{tree}")
			testkit.Git(t, r.worktree, "fetch", "-q", "origin")
			if c.side {
				branch := testkit.Git(t, r.worktree, "branch", "--show-current")
				testkit.Git(t, r.worktree, "checkout", "-q", "-b", "side")
				testkit.Git(t, r.worktree, "merge", "-q", "-s", "ours", "--no-edit", "origin/main")
				testkit.Git(t, r.worktree, "checkout", "-q", branch)
				testkit.Git(t, r.worktree, "merge", "-q", "--no-ff", "--no-edit", "side")
			} else {
				testkit.Git(t, r.worktree, "merge", "-q", "-s", "ours", "--no-edit", "origin/main")
			}
			r.headSHA = testkit.Git(t, r.worktree, "rev-parse", "HEAD")
			if got := testkit.Git(t, r.worktree, "rev-parse", "HEAD^{tree}"); got != tree {
				t.Fatalf("the merge changed the files: %s, want %s", got, tree)
			}
			r.claim(2 * time.Minute)
			if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || len(r.runs()) != runs+2 || strings.Contains(out, "(the same files)") {
				t.Fatalf("%d, %d new runs %s", code, len(r.runs())-runs, out)
			}
			// the diff from the reviewed head is empty: the prompt names the one from main's tip, which shows what was dropped
			whole := testkit.Git(t, r.worktree, "rev-parse", "origin/main") + ".." + r.headSHA
			if names := testkit.Git(t, r.worktree, "diff", "--name-only", whole); !slices.Contains(strings.Fields(names), c.file) {
				t.Fatalf("%s is not in the diff of %s: %q", c.file, whole, names)
			}
			for _, kind := range []string{"reviewer", "silent-failure"} {
				if p := r.prompts(kind); !strings.Contains(p, "Read the whole change again: `git diff "+whole+"`") || !strings.Contains(p, "Your earlier report: ") || !remergeRe.MatchString(p) {
					t.Errorf("%s was not given %s:\n%s", kind, whole, p)
				}
			}
		})
	}
}

// Findings answered without a changed file are the lead's to read: no run, no second round with the same findings.
func TestGateFindingsAnsweredWithoutAChange(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, gateReviewAnswer)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (4 findings)" {
		t.Fatalf("round 1: %d %s", code, out)
	}
	r.shiftSends(time.Minute)
	runs, sent := len(r.runs()), len(r.sends())
	r.sameTree(2 * time.Minute)
	for range 2 {
		if code, out, last := r.gate(); code != 3 || last != "gate: lead decides (fix round 1 was answered without a code change)" || len(r.runs()) != runs || len(r.sends()) != sent {
			t.Fatalf("%d %s", code, out)
		}
	}
	if heads := r.reviews()["reviewer"]; len(heads) != 1 {
		t.Errorf("findings recorded on the new head: %v", heads)
	}
}

// A report off the format in more than the text before "No findings." stays the lead's on such a head: no run.
func TestGateSameTreeKeepsAnUnparsedReview(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	r.answered()
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if _, err := gate.RecordReview(r.taskDir, kind, testkit.ReviewFile(t, "No findings.\nVerdict: fix first\n"), r.headSHA, &strings.Builder{}); err != nil {
			t.Fatal(err)
		}
	}
	r.sameTree(2 * time.Minute)
	for range 2 {
		if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (unparsed review reviewer: ") || len(r.runs()) != 0 {
			t.Fatalf("%d %s", code, out)
		}
	}
}

// The same branch while its parent is still open has one merge base: no round for a branch that only merged main.
func TestGateNoMergeRoundOnOneMergeBase(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	r.stackedOnShipped(false)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("%d %s", code, out)
	}
}

// Every other place that reads the base check takes the two merge bases as it takes a conflict.
func TestGateTwoMergeBasesInTheOtherPaths(t *testing.T) {
	r := newGateRig(t, testkit.GateClean)
	r.setBrief("session", pkgDev)
	r.stackedOnShipped(true)
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != twoBasesSent {
		t.Errorf("no dev-review-gate report: %d %s", code, out)
	}

	const why = "the head has 2 merge bases with origin/main, which GitHub does not merge"
	r = newGateRig(t, gateReviewAnswer)
	r.setBrief("session", "lead (dev-review-gate + fresh reviewer)")
	r.stackedOnShipped(true)
	r.answered()
	if code, out, last := r.gate(); code != 2 || last != "gate: incomplete (review dev-review-gate; base check: "+why+")" {
		t.Errorf("held back by findings: %d %s", code, out)
	}
	r.leadReview("dev-review-gate", testkit.GateClean)
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, devLead) || !strings.HasSuffix(last, "; base check: "+why+")") {
		t.Errorf("dev-review-gate recorded: %d %s", code, out)
	}

	r = newGateRig(t, testkit.GateClean)
	r.setBrief("subagent", testkit.PkgSpecS)
	r.stackedOnShipped(true)
	if code, out, _ := r.gate(); code != 2 {
		t.Fatalf("risk: %d %s", code, out)
	}
	if code, out, _ := r.gate("--risk-delivered"); code != 0 {
		t.Fatalf("risk delivered: %d %s", code, out)
	}
	r.claim(2 * time.Second)
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (Mode: subagent: "+why+"; send the executor") {
		t.Errorf("subagent: %d %s", code, out)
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
		"review round, then clean and a conflict": {gateReviewAnswer, testkit.GateClean, "the head now needs the base merged in"},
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
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @", "Base: no branch @", 1)+"\n## Context\nBase: x @ "+r.baseSHA+"\n")
	if code, out, last := r.gate(); code != 3 || last != "gate: lead decides (base check: the brief's Base line names no branch; write it as Base: <branch> @ <sha>)" {
		t.Fatalf("no branch: %d %s", code, out)
	}
}

// handMerge merges origin/main into the executor's tree, whose b.txt conflicts with it, and writes b.txt as content.
func (r *gateRig) handMerge(content string) {
	r.t.Helper()
	testkit.Git(r.t, r.worktree, "fetch", "-q", "origin")
	if exec.Command("git", "-C", r.worktree, "merge", "-q", "--no-edit", "origin/main").Run() == nil {
		r.t.Fatal("the merge has no conflict")
	}
	testkit.Write(r.t, filepath.Join(r.worktree, "b.txt"), content)
	testkit.Git(r.t, r.worktree, "commit", "-q", "-am", "merge main by hand")
	r.headSHA = testkit.Git(r.t, r.worktree, "rev-parse", "HEAD")
}

var remergeRe = regexp.MustCompile("`git (show --remerge-diff [0-9a-f]{40})`")

// A conflict resolved with one of the base's two lines: the diff since the reviewed head shows the line that was kept,
// and the command the prompt names prints the dropped one. The first review of such a head gets the command too.
func TestGateReviewShowsWhatAMergeDropped(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprintf("first review %v", first), func(t *testing.T) {
			gitIdentity(t)
			r := newGateRig(t, testkit.GateClean)
			r.origin("b.txt", "kept\ndropped\n")
			if !first {
				r.answered()
				if code, out, _ := r.gate(); code != 0 {
					t.Fatalf("first review: %d %s", code, out)
				}
				r.shiftSends(time.Minute)
			}
			reviewed := r.headSHA
			r.handMerge("b\nkept\n")
			if first {
				r.claim(0)
				r.answered()
			} else {
				os.Remove(filepath.Join(r.fake, "claude.log"))
				r.claim(2 * time.Minute)
				if d := testkit.Git(t, r.worktree, "diff", reviewed+".."+r.headSHA); strings.Contains(d, "dropped") {
					t.Fatalf("the usual range shows the dropped line: %s", d)
				}
			}
			if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" || len(r.runs()) != 2 {
				t.Fatalf("%d %s", code, out)
			}
			for _, kind := range []string{"reviewer", "silent-failure"} {
				p := r.prompts(kind)
				m := remergeRe.FindStringSubmatch(p)
				if m == nil || !strings.Contains(p, "Does each conflict keep both sides?") {
					t.Fatalf("%s: no command for the merge:\n%s", kind, p)
				}
				if got := testkit.Git(t, r.worktree, strings.Fields(m[1])...); !strings.Contains(got, "\n-dropped\n") {
					t.Errorf("%s: %s prints no dropped line:\n%s", kind, m[1], got)
				}
				if !first && !strings.Contains(p, "`git diff "+reviewed+".."+r.headSHA+"`") {
					t.Errorf("%s: the usual range is gone:\n%s", kind, p)
				}
			}
		})
	}
}

// A run that read only the usual range did not read the change when its prompt names a merge.
func TestGateReviewMustReadANamedMerge(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	r.origin("b.txt", "kept\ndropped\n")
	r.handMerge("b\nkept\n")
	r.claim(0)
	r.answered()
	base := testkit.Git(t, r.worktree, "rev-parse", "origin/main")
	r.transcript("silent-failure", toolCall{"Bash", "git diff " + base + ".." + r.headSHA, true, "", ""})
	code, out, last := r.gate()
	if code != 2 || last != "gate: incomplete (review silent-failure)" || !strings.Contains(out, "git show --remerge-diff") || len(r.reviews()["reviewer"]) != 1 {
		t.Fatalf("%d %s", code, out)
	}
	os.Remove(filepath.Join(r.fake, "transcript-silent-failure"))
	if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
		t.Fatalf("both read: %d %s", code, out)
	}
}

// One merge git cannot compare takes nothing from the others: the hand-made one is still named, and a first review is
// told of the other too.
func TestGateReviewNamesAMergeBesideAnUncomparedOne(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprintf("first review %v", first), func(t *testing.T) {
			gitIdentity(t)
			r := newGateRig(t, testkit.GateClean)
			r.origin("b.txt", "kept\ndropped\n")
			if !first {
				r.answered()
				if code, out, _ := r.gate(); code != 0 {
					t.Fatalf("first review: %d %s", code, out)
				}
				r.shiftSends(time.Minute)
			}
			r.handMerge("b\nkept\n")
			merge, branch := r.headSHA, testkit.Git(t, r.worktree, "branch", "--show-current")
			for _, side := range []string{"e", "f"} {
				testkit.Git(t, r.worktree, "checkout", "-q", "-b", side, merge)
				r.commitInWorktree(side+".txt", side+"\n", "feat: "+side)
			}
			testkit.Git(t, r.worktree, "checkout", "-q", branch)
			r.commitInWorktree("d.txt", "d\n", "feat: d")
			testkit.Git(t, r.worktree, "merge", "-q", "--no-edit", "e", "f")
			r.headSHA = r.treeHead()
			if first {
				r.claim(0)
				r.answered()
			} else {
				r.claim(2 * time.Minute)
			}
			if code, out, last := r.gate(); code != 0 || last != "gate: clean, ready for the lead's ship" {
				t.Fatalf("%d %s", code, out)
			}
			whole := testkit.Git(t, r.worktree, "rev-parse", "origin/main") + ".." + r.headSHA
			if p := r.prompts("reviewer"); !strings.Contains(p, "`git show --remerge-diff "+merge+"`") || !strings.Contains(p, "`git diff "+whole+"`") ||
				!strings.Contains(p, "Git could not compare every merge of this change with its own merge of the parents (the merge "+r.headSHA[:7]+" has 3 parents)") {
				t.Errorf("want %s, the merge %.7s and the uncompared %.7s:\n%s", whole, merge, r.headSHA, p)
			}
		})
	}
}

// A merge git made itself adds nothing to the prompt; one that git show cannot compare (three parents) gives the whole range.
func TestGateReviewOfOtherMerges(t *testing.T) {
	for name, octopus := range map[string]bool{"clean": false, "three parents": true} {
		t.Run(name, func(t *testing.T) {
			gitIdentity(t)
			r := newGateRig(t, testkit.GateClean)
			r.origin("c.txt", "c\n")
			r.answered()
			if code, out, _ := r.gate(); code != 0 {
				t.Fatalf("first review: %d %s", code, out)
			}
			r.shiftSends(time.Minute)
			from := r.headSHA
			if octopus {
				branch := testkit.Git(t, r.worktree, "branch", "--show-current")
				testkit.Git(t, r.worktree, "checkout", "-q", "-b", "side")
				r.commitInWorktree("e.txt", "e\n", "feat: e")
				testkit.Git(t, r.worktree, "checkout", "-q", branch)
				r.commitInWorktree("d.txt", "d\n", "feat: d")
				testkit.Git(t, r.worktree, "fetch", "-q", "origin")
				testkit.Git(t, r.worktree, "merge", "-q", "--no-edit", "origin/main", "side")
				from = testkit.Git(t, r.worktree, "rev-parse", "origin/main")
			} else {
				r.mergeBase()
				r.commitInWorktree("d.txt", "d\n", "feat: d")
			}
			r.headSHA = testkit.Git(t, r.worktree, "rev-parse", "HEAD")
			r.claim(2 * time.Minute)
			code, out, last := r.gate()
			if code != 0 || last != "gate: clean, ready for the lead's ship" || strings.Contains(out, "has 3 parents") != octopus {
				t.Fatalf("%d %s", code, out)
			}
			if p := r.prompts("reviewer"); !strings.Contains(p, "`git diff "+from+".."+r.headSHA+"`") || strings.Contains(p, "--remerge-diff") {
				t.Errorf("want the range from %s and no merge named:\n%s", from, p)
			}
		})
	}
}
