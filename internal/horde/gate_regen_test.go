package horde

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// Regenerable: a base conflict limited to the profile's generated file is resolved by the gate itself (base side, the
// project's command, a merge commit in the executor's tree); any other conflict still goes to the executor.

// regenScript is the project's regenerate command of the rigs: it writes gen.txt.
const regenScript = "printf 'regenerated\\n' > gen.txt"

// gitIdentity gives the git processes the gate starts an identity, as the executor's tree has one.
func gitIdentity(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@example.invalid")
	}
}

// originFiles gives the rig's repository an origin remote, a bare copy of main whose main gains one commit writing
// files; it returns the bare repository.
func (r *gateRig) originFiles(files map[string]string) string {
	r.t.Helper()
	bare := filepath.Join(r.t.TempDir(), "origin.git")
	testkit.Git(r.t, r.mainDir, "clone", "-q", "--bare", r.mainDir, bare)
	testkit.Git(r.t, r.mainDir, "remote", "add", "origin", bare)
	clone := filepath.Join(r.t.TempDir(), "c")
	testkit.Git(r.t, r.mainDir, "clone", "-q", "-b", "main", bare, clone)
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(clone, name)), 0o755); err != nil {
			r.t.Fatal(err)
		}
		testkit.Write(r.t, filepath.Join(clone, name), content)
		testkit.Git(r.t, clone, "add", name)
	}
	testkit.Git(r.t, clone, "commit", "-q", "-m", "base moved")
	testkit.Git(r.t, clone, "push", "-q", "origin", "HEAD:main")
	return bare
}

// newRegenRig is a ship-by-gate rig whose profile names gen.txt as Regenerable with cmd (plus extra lines), whose head
// writes gen.txt (the line regenScript reproduces; b.txt, as every gate rig) and whose origin's main writes base: past
// the risk phase.
func newRegenRig(t *testing.T, cmd string, base map[string]string, extra string) (*gateRig, string) {
	t.Helper()
	return newRegenRigTask(t, cmd, "regenerated\n", base, extra)
}

// newRegenRigTask is newRegenRig with the task's own content of gen.txt.
func newRegenRigTask(t *testing.T, cmd, task string, base map[string]string, extra string) (*gateRig, string) {
	t.Helper()
	gitIdentity(t)
	r := newShipGateRig(t, shipOn+"Regenerable: gen.txt -> "+cmd+"\n"+extra)
	r.commitInWorktree("gen.txt", task, "feat: gen")
	r.claim(0)
	bare := r.originFiles(base)
	r.answered()
	return r, bare
}

func (r *gateRig) treeHead() string { return testkit.Git(r.t, r.worktree, "rev-parse", "HEAD") }

// cleanAt: the executor's tree is clean at head, with no merge in progress.
func (r *gateRig) cleanAt(head string) {
	r.t.Helper()
	if got := r.treeHead(); got != head {
		r.t.Errorf("the tree is at %s, want %s", got, head)
	}
	if st := testkit.Git(r.t, r.worktree, "status", "--porcelain", "--untracked-files=all"); st != "" {
		r.t.Errorf("the tree is not clean:\n%s", st)
	}
	if exec.Command("git", "-C", r.worktree, "rev-parse", "-q", "--verify", "MERGE_HEAD").Run() == nil {
		r.t.Error("a merge is still in progress")
	}
}

type regenRecord struct{ From, To, Path, Ref, TS string }

func (r *gateRig) regenJSON() (regenRecord, bool) {
	var rec regenRecord
	data, err := os.ReadFile(filepath.Join(r.taskDir, "regen.json"))
	if err != nil {
		return rec, false
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		r.t.Fatal(err)
	}
	return rec, true
}

func TestGateRegeneratesAConflictOnlyInTheRegenerableFile(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "")
	claimed := r.headSHA
	code, out, last := r.gate()
	if code != 0 || last != "gate: shipped (pr:#7)" || !strings.HasPrefix(r.shipLog(), "ship ") {
		t.Fatalf("%d %s", code, out)
	}
	head := r.treeHead()
	if !strings.Contains(out, "\ngate: regenerated gen.txt (merge of origin/main, "+head[:7]+")\n") {
		t.Errorf("no regenerated line for %s:\n%s", head[:7], out)
	}
	base := testkit.Git(t, r.mainDir, "rev-parse", "refs/remotes/origin/main")
	if p := testkit.Git(t, r.worktree, "rev-parse", "HEAD^1", "HEAD^2"); p != claimed+"\n"+base {
		t.Errorf("parents of the merge: %s, want %s and %s", p, claimed, base)
	}
	if got := testkit.Git(t, r.worktree, "show", "HEAD:gen.txt"); got != "regenerated" {
		t.Errorf("gen.txt in the merge: %q", got)
	}
	r.cleanAt(head)
	rec, ok := r.regenJSON()
	if !ok || rec.From != claimed || rec.To != head || rec.Path != "gen.txt" || rec.Ref != "origin/main" || rec.TS == "" {
		t.Errorf("regen.json: %+v", rec)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "fix-round-1.md")); err == nil {
		t.Error("a merge round was written")
	}
}

// git checkout --theirs, while the base is merged into the task branch, is the base side; the command reads it (and
// appends the task's line, which the gate requires in the result).
func TestGateRegenCommandSeesTheBaseSide(t *testing.T) {
	r, _ := newRegenRig(t, "printf 'regenerated\\n' >> gen.txt", map[string]string{"gen.txt": "base\n"}, "")
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Git(t, r.worktree, "show", "HEAD:gen.txt"); got != "base\nregenerated" {
		t.Errorf("gen.txt in the merge: %q, want the base side, then the command's line", got)
	}
}

// A command that leaves the base side as it is: the task's only added line is whitespace, which is no loss.
func TestGateRegenNoOpCommandKeepsTheBaseSide(t *testing.T) {
	r, _ := newRegenRigTask(t, "true", " \n", map[string]string{"gen.txt": "base\n"}, "")
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Git(t, r.worktree, "show", "HEAD:gen.txt"); got != "base" {
		t.Errorf("gen.txt in the merge: %q, want the base side", got)
	}
}

// A file git takes for binary is compared too: its dropped line still sends the merge round.
func TestGateRegenBinaryFileDroppingATaskLineSendsMergeRound(t *testing.T) {
	r, _ := newRegenRigTask(t, regenScript, "bin\x00hand\nregenerated\n", map[string]string{"gen.txt": "base\n"}, "")
	code, out, last := r.gate()
	if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	r.cleanAt(r.headSHA)
	if text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")); !strings.Contains(text, "failed at regenerate: the result drops 1 line(s) the task added to gen.txt") {
		t.Errorf("fix-round-1.md: %q", text)
	}
}

// A checkout conversion (core.autocrlf) is no loss: the command writes CRLF, git add stores LF, and the check reads the
// staged file, not the working one.
func TestGateRegenCRLFCommandStillRegenerates(t *testing.T) {
	r, _ := newRegenRig(t, "printf 'regenerated\\r\\n' > gen.txt", map[string]string{"gen.txt": "base\n"}, "")
	testkit.Git(t, r.mainDir, "config", "core.autocrlf", "true")
	if code, out, last := r.gate(); code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("%d %s", code, out)
	}
}

// A file only partly generated: the task's hand-written line is not in the regenerated result, so the gate aborts and
// sends the merge round naming it, the tree back at the claimed head; the generated line the command reproduces and a
// whitespace-only line are no loss.
func TestGateRegenDroppingATaskLineSendsMergeRound(t *testing.T) {
	r, _ := newRegenRigTask(t, regenScript, "hand = 1\n  \nregenerated\n", map[string]string{"gen.txt": "base\n"}, "")
	code, out, last := r.gate()
	if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	r.cleanAt(r.headSHA)
	if _, ok := r.regenJSON(); ok {
		t.Error("regen.json written")
	}
	const want = "The gate's regeneration of gen.txt failed at regenerate: the result drops 1 line(s) the task added to gen.txt (first: hand = 1); merge it by hand; the tree is back at "
	if text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")); !strings.Contains(text, want) || !strings.Contains(text, "\n- [merge] origin/main moved") {
		t.Errorf("fix-round-1.md: %q", text)
	}
}

func TestGateRegenAnotherConflictSendsMergeRound(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n", "b.txt": "theirs\n"}, "")
	code, out, last := r.gate()
	if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	r.cleanAt(r.headSHA)
	if _, ok := r.regenJSON(); ok {
		t.Error("regen.json written")
	}
	if text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")); !strings.Contains(text, "in: b.txt, gen.txt.") && !strings.Contains(text, "in: gen.txt, b.txt.") {
		t.Errorf("%q", text)
	}
}

// Each failed step aborts the merge, leaves the tree clean at the claimed head and sends the merge round naming it.
func TestGateRegenFailureSendsMergeRound(t *testing.T) {
	for name, c := range map[string]struct{ cmd, want string }{
		"command fails":         {"echo boom; exit 3", "failed at command: exit status 3; last output line: boom"},
		"edits another file":    {regenScript + "; echo changed > a.txt", "failed at check: the command changed a.txt"},
		"leaves untracked file": {regenScript + "; echo junk > left.txt", "failed at check: the command left untracked left.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newRegenRig(t, c.cmd, map[string]string{"gen.txt": "base\n"}, "")
			code, out, last := r.gate()
			if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
				t.Fatalf("%d %s", code, out)
			}
			r.cleanAt(r.headSHA)
			if _, ok := r.regenJSON(); ok {
				t.Error("regen.json written")
			}
			text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md"))
			if !strings.Contains(text, "The gate's regeneration of gen.txt "+c.want) || !strings.Contains(text, "\n- [merge] origin/main moved") {
				t.Errorf("fix-round-1.md: %q", text)
			}
		})
	}
}

func TestGateRegenBadValueCallsLead(t *testing.T) {
	for _, v := range []string{"gen.txt", "/abs/gen.txt -> x", "../gen.txt -> x", "a/../../gen.txt -> x", "gen*.txt -> x", "gen.txt -> "} {
		t.Run(v, func(t *testing.T) {
			gitIdentity(t)
			r := newShipGateRig(t, shipOn+"Regenerable: "+v+"\n")
			r.commitInWorktree("gen.txt", "task\n", "feat: gen")
			r.claim(0)
			r.originFiles(map[string]string{"gen.txt": "base\n"})
			r.answered()
			code, out, last := r.gate()
			if code != 3 || !strings.HasPrefix(last, "gate: lead decides (Regenerable: ") || r.shipLog() != "" {
				t.Fatalf("%d %s", code, out)
			}
			r.cleanAt(r.headSHA)
		})
	}
}

// The dev-review-gate path keeps its merge round: no regeneration.
func TestGateRegenNotInDevReviewPath(t *testing.T) {
	gitIdentity(t)
	r := newGateRig(t, testkit.GateClean)
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"), gateProfile+"## Ship\nRegenerable: b.txt -> "+regenScript+"\n")
	r.setBrief("session", pkgDev)
	r.origin("b.txt", "theirs\n")
	r.devReviewed()
	if code, out, last := r.gate(); code != 0 || last != devMergeLine(r) {
		t.Fatalf("%d %s", code, out)
	}
	r.mergeRound("1")
	r.cleanAt(r.headSHA)
}

// Without an origin remote (Ship command: merge) the merge round goes out as before.
func TestGateRegenOffWithoutOrigin(t *testing.T) {
	gitIdentity(t)
	r := newShipGateRig(t, "Ship command: merge\nShip by gate: on\nRegenerable: b.txt -> "+regenScript+"\n")
	testkit.Write(t, filepath.Join(r.mainDir, "b.txt"), "theirs\n")
	testkit.Git(t, r.mainDir, "add", "b.txt")
	testkit.Git(t, r.mainDir, "commit", "-q", "-m", "base moved")
	r.answered()
	if code, out, last := r.gate(); code != 0 || last != "gate: merge round 1 sent (conflict with main)" {
		t.Fatalf("%d %s", code, out)
	}
	r.cleanAt(r.headSHA)
}

// Regenerate, stop at a lead check, record it on the new head, run the gate again: the real horde ship ships the
// regenerated merge and records it in ship.json.
func TestGateRegenLeadCheckRecordRerunShips(t *testing.T) {
	r, bare := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
	testkit.Write(t, filepath.Join(r.mainDir, ".horde", "profile.md"),
		gateProfile+"## Ship\n"+shipLabel+"echo DONE\nShip by gate: on\nLead checks before ship: smoke\nRegenerable: gen.txt -> "+regenScript+"\n")
	// queueGH, plus the title and body horde ship reads before it ships (the in-process tests stub that read)
	testkit.Executable(t, filepath.Join(r.bin, "gh"), "#!/bin/sh\ncase \"$*\" in *\"--json title,body\"*) echo '{\"title\":\"t\",\"body\":\"b\"}'; exit 0 ;; esac\n"+queueGH)
	t.Setenv("ORIGIN", bare)
	t.Setenv("FAKE_CROSS", "false")
	t.Setenv("FAKE_PULL_LAG", "")
	t.Setenv("FAKE_KILL", "")
	t.Setenv("FAKE_GH_NOJSON", "")
	t.Setenv("GH_HINT", ghHint)
	orig := gate.HordePath
	gate.HordePath = func() (string, error) { return testkit.Binary(t), nil }
	t.Cleanup(func() { gate.HordePath = orig })

	claimed := r.headSHA
	code, out, last := r.gate()
	head := r.treeHead()
	if code != 3 || !strings.Contains(out, "gate: regenerated gen.txt (merge of origin/main, "+head[:7]+")") ||
		!strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") {
		t.Fatalf("first run: %d %s", code, out)
	}
	// on the claimed head: HORDE_HEAD, by which a ship command reads the record, is the accepted head
	if code, out := r.record("smoke", "pass", "ok\n"); code != 0 || !strings.Contains(out, "gate: recorded smoke pass on "+claimed[:7]) {
		t.Fatalf("record: %d %s", code, out)
	}
	if rec := testkit.Read(t, filepath.Join(r.taskDir, "preship", "smoke.json")); !strings.Contains(rec, `"made_on": "`+head+`"`) {
		t.Errorf("the record does not name the merge the check ran on: %s", rec)
	}
	code, out, last = r.gate()
	if code != 0 || last != "gate: shipped (pr:#7)" {
		t.Fatalf("rerun: %d %s", code, out)
	}
	for _, kind := range []string{"reviewer", "silent-failure"} { // the rerun works on the merge; the claimed head's reviews carry
		if !strings.Contains(out, "review "+kind+": carried over from "+claimed[:7]+" (the gate's regenerated merge of it, regen.json)\n") {
			t.Errorf("review %s not carried to the merge:\n%s", kind, out)
		}
	}
	pa, _ := readShip(t, filepath.Join(r.taskDir, "ship.json"))["post_accept"].(map[string]any)
	if pa == nil || pa["regenerated"] != "gen.txt" || pa["from"] != claimed || pa["to"] != head {
		t.Errorf("post_accept: %v", pa)
	}
}

// A smoke pass before docs-only commits reaches the merge the gate regenerates from the new claim, as a pass on that
// claim does.
func TestGateRegenCarriesAnOlderLeadCheckPass(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\nPost-accept paths: docs/**\n")
	made := r.headSHA
	r.mustRecord("smoke", "pass", "ok\n")
	r.commitFiles("docs: a", "docs/a.md")
	r.claim(3 * time.Second)
	code, out, last := r.gate()
	if code != 0 || last != "gate: shipped (pr:#7)" || !strings.Contains(out, "\ngate: regenerated gen.txt (merge of origin/main, "+r.treeHead()[:7]+")\n") ||
		!strings.Contains(out, "lead check smoke: carried over from "+made[:7]+" (later commits touch only Post-accept paths)\n") {
		t.Fatalf("%d %s", code, out)
	}
}

// regen.json naming a hand-made merge of a commit origin's Base does not hold is not a regeneration: the gate and
// gate --record refuse the moved tree.
func TestGateRegenRefusesAMergeOfAnotherBranch(t *testing.T) {
	gitIdentity(t)
	r := newShipGateRig(t, shipOn+"Regenerable: gen.txt -> "+regenScript+"\nLead checks before ship: smoke\n")
	r.commitInWorktree("gen.txt", "task\n", "feat: gen")
	r.claim(0)
	r.originFiles(map[string]string{"c.txt": "c\n"})
	testkit.Git(t, r.mainDir, "fetch", "-q", "origin")
	r.answered()
	claimed := r.headSHA
	testkit.Git(t, r.mainDir, "branch", "side", r.baseSHA)
	side := filepath.Join(t.TempDir(), "side")
	testkit.Git(t, r.mainDir, "worktree", "add", "-q", side, "side")
	testkit.Write(t, filepath.Join(side, "gen.txt"), "side\n")
	testkit.Write(t, filepath.Join(side, "evil.go"), "package evil\n")
	testkit.Git(t, side, "add", ".")
	testkit.Git(t, side, "commit", "-q", "-m", "side")
	exec.Command("git", "-C", r.worktree, "merge", "--no-ff", "--no-commit", "side").Run() // conflicts in gen.txt
	testkit.Write(t, filepath.Join(r.worktree, "gen.txt"), "regenerated\n")
	testkit.Git(t, r.worktree, "add", "gen.txt")
	testkit.Git(t, r.worktree, "commit", "-q", "--no-edit")
	to := r.treeHead()
	testkit.Write(t, filepath.Join(r.taskDir, "regen.json"), `{"from":"`+claimed+`","to":"`+to+`","path":"gen.txt","ref":"origin/main","ts":"x"}`)
	code, out, _ := r.gate()
	if code != 1 || !strings.Contains(out, "(regen.json: the merge ") || !strings.Contains(out, "which origin/main does not contain)") {
		t.Fatalf("gate: %d %s", code, out)
	}
	if code, out := r.record("smoke", "pass", "ok\n"); code != 1 || !strings.Contains(out, "is not at the claimed head") {
		t.Fatalf("record: %d %s", code, out)
	}
}

// A filter or merge driver in the repository's own config (which the executor can write) stops the regeneration before
// any git process could run it: the merge round goes out naming the key.
func TestGateRegenRefusesARepositoryDriver(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "")
	testkit.Git(t, r.mainDir, "config", "merge.evil.driver", "true")
	code, out, last := r.gate()
	if code != 0 || last != "gate: merge round 1 sent (conflict with origin/main)" || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
	r.cleanAt(r.headSHA)
	if text := testkit.Read(t, filepath.Join(r.taskDir, "fix-round-1.md")); !strings.Contains(text, "The gate's regeneration of gen.txt failed at config: the repository's own git config defines merge.evil.driver;") {
		t.Errorf("fix-round-1.md: %q", text)
	}
}

// A driver added after the regeneration stops the rerun and gate --record before they run git status or merge-tree in
// the tree.
func TestGateRegenRerunRefusesARepositoryDriver(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check smoke on ") {
		t.Fatalf("first run: %d %s", code, out)
	}
	testkit.Git(t, r.mainDir, "config", "filter.evil.clean", "true")
	const want = "(regen.json: the repository's own git config defines filter.evil.clean; the gate runs no filter or merge driver)"
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, want) {
		t.Fatalf("rerun: %d %s", code, out)
	}
	if code, out := r.record("smoke", "pass", "ok\n"); code != 1 || !strings.Contains(out, "is not at the claimed head") {
		t.Fatalf("record: %d %s", code, out)
	}
}

// On the gate's regenerated merge horde gate --record takes a result, so the refusal of horde ship names that command.
func TestLeadCheckRefusalOnARegeneratedMerge(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
	claimed := r.headSHA
	if code, out, _ := r.gate(); code != 3 {
		t.Fatalf("%d %s", code, out)
	}
	whys, _ := gate.LeadCheckRefusals(r.taskDir, r.mainDir, claimed, r.treeHead(), true, nil)
	if len(whys) != 1 || !strings.Contains(whys[0], "horde gate --record smoke ") || strings.Contains(whys[0], "claim completion again") {
		t.Errorf("%q", whys)
	}
}

// The gate's own regeneration merge is named to the reviewer like any other that is not git's own result, with the command
// that makes the file: no record in the task directory takes a merge out of the review.
func TestGateReviewNamesTheRegeneration(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
	if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "gate: regenerated gen.txt") {
		t.Fatalf("first run: %d %s", code, out)
	}
	merge := r.treeHead()
	r.commitInWorktree("d.txt", "d\n", "fix: d")
	r.claim(2 * time.Minute)
	runs := len(r.runs())
	if code, out, _ := r.gate(); code != 3 || len(r.runs()) != runs+2 {
		t.Fatalf("%d %s", code, out)
	}
	if p := r.prompts("reviewer"); !strings.Contains(p, "`git show --remerge-diff "+merge+"`") || !strings.Contains(p, "Not asked of the lines of gen.txt that `"+regenScript+"` generates; a hand-written line of the base dropped there is still a finding.") {
		t.Errorf("the merge or its generated file is not named:\n%s", p)
	}
}

// regenNewerThanClaim backdates every send row before any claim in the test, claims again with r.claim(0), sleeps past
// the second boundary so the regeneration merge's file and reflog dates are strictly newer than stop-check.json's
// checked_at, and returns the claimed head.
func (r *gateRig) regenNewerThanClaim() string {
	r.t.Helper()
	sends := filepath.Join(r.taskDir, "sends.jsonl")
	testkit.Write(r.t, sends, regexp.MustCompile(`"at":"[^"]*"`).ReplaceAllString(testkit.Read(r.t, sends), `"at":"2026-01-02T03:04:05Z"`))
	r.claim(0)
	time.Sleep(1100 * time.Millisecond) // file dates come from the reflog, in whole seconds
	return r.headSHA
}

// A second horde gate on the same claim after the gate's own regeneration merge (whose files are newer than the claim)
// goes on; horde report check --accept run alone keeps refusing by file time.
func TestGateRegenRerunAcceptsMergeNewerThanClaim(t *testing.T) {
	// c.txt gives the merge a new blob whose reflog date is strictly newer than the claim (gen.txt keeps the task's blob).
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n", "c.txt": "c\n"}, "Lead checks before ship: smoke\n")
	claimed := r.regenNewerThanClaim()
	code, out, last := r.gate()
	head := r.treeHead()
	if code != 3 || !strings.Contains(out, "gate: regenerated gen.txt (merge of origin/main, "+head[:7]+")") ||
		!strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") {
		t.Fatalf("first run: %d %s", code, out)
	}
	if code, out := horde(t, "report", "check", "--accept", r.taskDir); code != 1 || !strings.Contains(out, "after the stop check at ") {
		t.Fatalf("report check --accept alone should keep refusing by file time: %d %s", code, out)
	}
	code, out, last = r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") {
		t.Fatalf("second run: %d %s", code, out)
	}
	for _, kind := range []string{"reviewer", "silent-failure"} {
		if !strings.Contains(out, "review "+kind+": carried over from "+claimed[:7]+" (the gate's regenerated merge of it, regen.json)\n") {
			t.Errorf("review %s not carried to the merge:\n%s", kind, out)
		}
	}
}

// regen.json written by hand naming a merge of origin/main that also changes another file stays refused.
func TestGateRegenRerunRefusesHandMergeWithExtraFile(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
	claimed := r.regenNewerThanClaim()
	testkit.Git(t, r.mainDir, "fetch", "-q", "origin")
	exec.Command("git", "-C", r.worktree, "merge", "--no-ff", "--no-commit", "refs/remotes/origin/main").Run() // conflicts in gen.txt
	testkit.Write(t, filepath.Join(r.worktree, "gen.txt"), "regenerated\n")
	testkit.Write(t, filepath.Join(r.worktree, "other.txt"), "extra\n")
	testkit.Git(t, r.worktree, "add", "gen.txt", "other.txt")
	testkit.Git(t, r.worktree, "commit", "-q", "--no-edit")
	to := r.treeHead()
	testkit.Write(t, filepath.Join(r.taskDir, "regen.json"), `{"from":"`+claimed+`","to":"`+to+`","path":"gen.txt","ref":"origin/main","ts":"x"}`)
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
		t.Fatalf("gate (newer merge): %d %s", code, out)
	}
	r.stopCheck(time.Minute, false)
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "(regen.json: other.txt changed beyond the merge of ") {
		t.Fatalf("gate (later claim): %d %s", code, out)
	}
}

// regen.json written by hand naming a conflict-free base merge is not a regeneration merge: regenHead refuses it and
// does not skip the clock check.
func TestGateRegenRerunRefusesConflictFreeBaseMerge(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"c.txt": "c\n"}, "Lead checks before ship: smoke\nPost-accept paths: docs/**\n")
	claimed := r.regenNewerThanClaim()
	testkit.Git(t, r.mainDir, "fetch", "-q", "origin")
	testkit.Git(t, r.worktree, "merge", "-q", "--no-ff", "--no-edit", "refs/remotes/origin/main")
	to := r.treeHead()
	testkit.Write(t, filepath.Join(r.taskDir, "regen.json"), `{"from":"`+claimed+`","to":"`+to+`","path":"gen.txt","ref":"origin/main","ts":"x"}`)
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
		t.Fatalf("gate (newer merge): %d %s", code, out)
	}
	r.stopCheck(time.Minute, false)
	if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "did not conflict in gen.txt") {
		t.Fatalf("gate (later claim): %d %s", code, out)
	}
}

// The gate's own regeneration merge plus an uncommitted change, one more commit, or a changed report.json stays refused.
func TestGateRegenRerunRefusesTamperedMergeOrReport(t *testing.T) {
	t.Run("uncommitted tracked change", func(t *testing.T) {
		r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
		r.regenNewerThanClaim()
		if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "gate: regenerated gen.txt") {
			t.Fatalf("first run: %d %s", code, out)
		}
		testkit.Write(t, filepath.Join(r.worktree, "a.txt"), "dirty\n")
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
			t.Fatalf("gate: %d %s", code, out)
		}
	})
	t.Run("untracked file", func(t *testing.T) {
		r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n", "c.txt": "c\n"}, "Lead checks before ship: smoke\n")
		r.regenNewerThanClaim()
		if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "gate: regenerated gen.txt") {
			t.Fatalf("first run: %d %s", code, out)
		}
		testkit.Write(t, filepath.Join(r.worktree, "untracked.txt"), "dirty\n")
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
			t.Fatalf("gate: %d %s", code, out)
		}
	})
	t.Run("one more commit", func(t *testing.T) {
		r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
		r.regenNewerThanClaim()
		if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "gate: regenerated gen.txt") {
			t.Fatalf("first run: %d %s", code, out)
		}
		r.commitInWorktree("extra.txt", "extra\n", "feat: extra")
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
			t.Fatalf("gate: %d %s", code, out)
		}
	})
	t.Run("one more commit on gen.txt with regen.json updated", func(t *testing.T) {
		r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n", "c.txt": "c\n"}, "Lead checks before ship: smoke\n")
		claimed := r.regenNewerThanClaim()
		if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "gate: regenerated gen.txt") {
			t.Fatalf("first run: %d %s", code, out)
		}
		r.commitInWorktree("gen.txt", "hand edited\n", "fix: hand edit gen")
		to := r.treeHead()
		r.headSHA = claimed // keep the original claimed head for the later stop check below
		testkit.Write(t, filepath.Join(r.taskDir, "regen.json"), `{"from":"`+claimed+`","to":"`+to+`","path":"gen.txt","ref":"origin/main","ts":"x"}`)
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
			t.Fatalf("gate (newer merge): %d %s", code, out)
		}
		r.stopCheck(time.Minute, false)
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "not the merge commit") {
			t.Fatalf("gate (later claim): %d %s", code, out)
		}
	})
	t.Run("spoofed refs/remotes/origin/main", func(t *testing.T) {
		r, _ := newRegenRig(t, regenScript, map[string]string{"c.txt": "c\n"}, "Lead checks before ship: smoke\n")
		claimed := r.regenNewerThanClaim()
		testkit.Git(t, r.mainDir, "branch", "side", r.baseSHA)
		side := filepath.Join(t.TempDir(), "side")
		testkit.Git(t, r.mainDir, "worktree", "add", "-q", side, "side")
		testkit.Write(t, filepath.Join(side, "gen.txt"), "side\n")
		testkit.Write(t, filepath.Join(side, "evil.go"), "package evil\n")
		testkit.Git(t, side, "add", ".")
		testkit.Git(t, side, "commit", "-q", "-m", "side")
		sideSHA := testkit.Git(t, side, "rev-parse", "HEAD")
		testkit.Git(t, r.worktree, "update-ref", "refs/remotes/origin/main", sideSHA)
		exec.Command("git", "-C", r.worktree, "merge", "--no-ff", "--no-commit", "refs/remotes/origin/main").Run() // conflicts in gen.txt
		testkit.Write(t, filepath.Join(r.worktree, "gen.txt"), "regenerated\n")
		testkit.Git(t, r.worktree, "add", "gen.txt")
		testkit.Git(t, r.worktree, "commit", "-q", "--no-edit")
		to := r.treeHead()
		testkit.Write(t, filepath.Join(r.taskDir, "regen.json"), `{"from":"`+claimed+`","to":"`+to+`","path":"gen.txt","ref":"origin/main","ts":"x"}`)
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "after the stop check at ") || !strings.Contains(out, "claim completion again") {
			t.Fatalf("gate (newer merge): %d %s", code, out)
		}
		r.stopCheck(time.Minute, false)
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "which origin/main does not contain") {
			t.Fatalf("gate (later claim): %d %s", code, out)
		}
	})
	t.Run("report.json changed", func(t *testing.T) {
		r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\n")
		r.regenNewerThanClaim()
		if code, out, _ := r.gate(); code != 3 || !strings.Contains(out, "gate: regenerated gen.txt") {
			t.Fatalf("first run: %d %s", code, out)
		}
		rp := filepath.Join(r.taskDir, "report.json")
		testkit.Write(t, rp, strings.Replace(testkit.Read(t, rp), `"summary": "done"`, `"summary": "changed"`, 1))
		if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, "stop-check.json: report.json changed after the stop check; the executor must claim completion again") {
			t.Fatalf("gate: %d %s", code, out)
		}
	})
}
