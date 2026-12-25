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

// A task stacked on another task's branch A whose ship merged A into origin's main and deleted it (2026-12-14): gate
// and ship read origin's main as the base, and say so once per run.

const (
	goneNote     = "base: A is gone from origin and merged into main: using main\n"
	unprovenNote = "base: A is gone from origin; merge into main not proven (a squash?): using main\n"
)

// stackOn pushes branch A to origin, one commit writing stack.txt on origin's main, fetches it into main and returns
// the clone that made it and A's tip.
func stackOn(t *testing.T, main, origin string) (clone, a string) {
	t.Helper()
	clone = filepath.Join(t.TempDir(), "c")
	testkit.Git(t, main, "clone", "-q", "-b", "main", origin, clone)
	testkit.Git(t, clone, "checkout", "-q", "-b", "A")
	a = commitFiles(t, clone, map[string]string{"stack.txt": "a\n"}, "A")
	testkit.Git(t, clone, "push", "-q", "origin", "A")
	testkit.Git(t, main, "fetch", "-q", "origin")
	return clone, a
}

// landA lands A on origin's main as mode says (merge: a merge commit; squash: one squashed commit; none: nothing),
// moves main on with c.txt and files, deletes A on origin and fetches into main, whose stale origin/A stays.
func landA(t *testing.T, main, clone, mode string, files map[string]string) {
	t.Helper()
	testkit.Git(t, clone, "checkout", "-q", "main")
	switch mode {
	case "merge":
		testkit.Git(t, clone, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "-q", "--no-ff", "-m", "merge A", "A")
	case "squash":
		testkit.Git(t, clone, "merge", "-q", "--squash", "A")
		testkit.Git(t, clone, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "A squashed")
	}
	all := map[string]string{"c.txt": "c\n"}
	for k, v := range files {
		all[k] = v
	}
	commitFiles(t, clone, all, "main moved")
	testkit.Git(t, clone, "push", "-q", "origin", "main", ":A")
	testkit.Git(t, main, "fetch", "-q", "origin")
}

// The gate's regeneration on such a task merges origin/main, and the next run and gate --record accept it.
func TestGateRegenOnAGoneBase(t *testing.T) {
	for _, mode := range []string{"merge", "squash"} {
		t.Run(mode, func(t *testing.T) {
			gitIdentity(t)
			r := newShipGateRig(t, shipOn+"Regenerable: gen.txt -> "+regenScript+"\nLead checks before ship: smoke\n")
			bare := filepath.Join(t.TempDir(), "origin.git")
			testkit.Git(t, r.mainDir, "clone", "-q", "--bare", r.mainDir, bare)
			testkit.Git(t, r.mainDir, "remote", "add", "origin", bare)
			clone, a := stackOn(t, r.mainDir, bare)
			testkit.Git(t, r.worktree, "reset", "-q", "--hard", a)
			r.commitInWorktree("b.txt", "b\n", "feat: b")
			r.commitInWorktree("gen.txt", "regenerated\n", "feat: gen")
			brief := filepath.Join(r.taskDir, "brief.md")
			testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA, "Base: A @ "+a, 1))
			r.baseSHA = a
			r.claim(0)
			landA(t, r.mainDir, clone, mode, map[string]string{"gen.txt": "base\n"})
			r.answered()
			// a claim of now, answering a risk list sent before it; the regeneration writes gen.txt after it
			sends := filepath.Join(r.taskDir, "sends.jsonl")
			testkit.Write(t, sends, regexp.MustCompile(`"at":"[^"]*"`).ReplaceAllString(testkit.Read(t, sends), `"at":"2026-01-02T03:04:05Z"`))
			if matches, _ := filepath.Glob(filepath.Join(os.Getenv("HORDE_HOME"), "mail", "*", "*.json")); len(matches) > 0 {
				for _, mf := range matches {
					testkit.Write(t, mf, regexp.MustCompile(`"taken":\s*"[^"]*"`).ReplaceAllString(testkit.Read(t, mf), `"taken":"2026-01-02T03:04:05Z"`))
				}
			}
			r.claim(0)
			time.Sleep(1100 * time.Millisecond) // file dates come from the reflog, in whole seconds
			claimed := r.headSHA
			code, out, last := r.gate()
			head := r.treeHead()
			if code != 3 || !strings.Contains(out, "gate: regenerated gen.txt (merge of origin/main, "+head[:7]+")") ||
				!strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") || strings.Count(out, goneNote) != 1 {
				t.Fatalf("first run: %d %s", code, out)
			}
			if rec, ok := r.regenJSON(); !ok || rec.Ref != "origin/main" || rec.From != claimed || rec.To != head {
				t.Errorf("regen.json: %+v", rec)
			}
			// silent-failure F2 of 855aae2: an origin that cannot be read is named, not taken for a bad regen.json
			url := testkit.Git(t, r.mainDir, "remote", "get-url", "origin")
			testkit.Git(t, r.mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
			const unresolved = "the Base branch could not be resolved on origin (git ls-remote"
			// the merge is newer than the claim: refused, the file named, a new claim asked for and origin named as its condition
			if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, " changed at ") ||
				!strings.Contains(out, "; the executor must claim completion again, once origin can be read: ") || !strings.Contains(out, unresolved) {
				t.Fatalf("unreadable origin, refused by the acceptance: %d %s", code, out)
			}
			testkit.Git(t, r.mainDir, "remote", "set-url", "origin", url)
			if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") || strings.Count(out, goneNote) != 1 {
				t.Fatalf("a readable origin goes on after its regeneration merge: %d %s", code, out)
			}
			testkit.Git(t, r.mainDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
			r.claim(time.Minute) // later than the gate's own merge, however slow the machine is: the gate's own check of the merge
			if code, out, _ := r.gate(); code != 1 || !strings.Contains(out, unresolved) ||
				!strings.Contains(out, "; run horde gate again once origin can be read") || strings.Contains(out, "claim completion again") {
				t.Fatalf("unreadable origin, refused by the gate: %d %s", code, out)
			}
			if code, out := r.record("smoke", "pass", "ok\n"); code != 1 || !strings.Contains(out, "(regen.json: it merged \"origin/main\", not origin/A, and the Base branch could not be resolved") ||
				!strings.Contains(out, ": run horde gate --record again once origin can be read") {
				t.Fatalf("record, unreadable origin: %d %s", code, out)
			}
			if whys, _ := gate.LeadCheckRefusals(r.taskDir, r.mainDir, claimed, head, true, nil); len(whys) != 1 || !strings.HasSuffix(whys[0], "; run horde ship again once origin can be read") {
				t.Errorf("refusals, unreadable origin: %q", whys)
			}
			testkit.Git(t, r.mainDir, "remote", "set-url", "origin", url)
			if code, out := r.record("smoke", "pass", "ok\n"); code != 0 || !strings.Contains(out, "gate: recorded smoke pass on "+claimed[:7]) {
				t.Fatalf("record: %d %s", code, out)
			}
			code, out, last = r.gate()
			if code != 0 || last != "gate: shipped (pr:#7)" || strings.Count(out, goneNote) != 1 {
				t.Fatalf("rerun: %d %s", code, out)
			}
		})
	}
}

// When the gate regenerates against origin/A while A is open, and A is then merged into main and deleted on origin,
// the next gate run and gate --record do not treat the gone branch as an unreadable origin: regenHead checks the
// remaining origin/A ref without fetching (horde ship fetches and checks the parent again) and proceeds.
func TestGateRegenOnABaseDeletedAfterRegen(t *testing.T) {
	gitIdentity(t)
	r := newShipGateRig(t, shipOn+"Regenerable: gen.txt -> "+regenScript+"\nLead checks before ship: smoke\n")
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.mainDir, "clone", "-q", "--bare", r.mainDir, bare)
	testkit.Git(t, r.mainDir, "remote", "add", "origin", bare)
	clone, a := stackOn(t, r.mainDir, bare)
	testkit.Git(t, r.worktree, "reset", "-q", "--hard", a)
	r.commitInWorktree("b.txt", "b\n", "feat: b")
	r.commitInWorktree("gen.txt", "regenerated\n", "feat: gen")
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA, "Base: A @ "+a, 1))
	r.baseSHA = a
	r.claim(2 * time.Second)
	// Move A ahead with a conflict in gen.txt and a new file a2.txt while A is still open on origin.
	testkit.Git(t, clone, "checkout", "-q", "A")
	commitFiles(t, clone, map[string]string{"gen.txt": "base\n", "a2.txt": "a2\n"}, "A moved")
	testkit.Git(t, clone, "push", "-q", "origin", "A")
	r.answered()
	r.dateSends("2026-01-02T03:04:05Z")
	r.claim(0)
	time.Sleep(1100 * time.Millisecond) // file dates come from the reflog, in whole seconds
	claimed := r.headSHA
	code, out, last := r.gate()
	head := r.treeHead()
	if code != 3 || !strings.Contains(out, "gate: regenerated gen.txt (merge of origin/A, "+head[:7]+")") ||
		!strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") {
		t.Fatalf("first run: %d %s", code, out)
	}
	if rec, ok := r.regenJSON(); !ok || rec.Ref != "origin/A" || rec.From != claimed || rec.To != head {
		t.Errorf("regen.json: %+v", rec)
	}
	// Now A is merged into origin/main and deleted on origin.
	landA(t, r.mainDir, clone, "merge", nil)
	code, out, last = r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check smoke on "+head[:7]+": no result recorded;") || strings.Count(out, goneNote) != 1 {
		t.Fatalf("rerun after A deleted: %d %s", code, out)
	}
	if code, out := r.record("smoke", "pass", "ok\n"); code != 0 || !strings.Contains(out, "gate: recorded smoke pass on "+claimed[:7]) {
		t.Fatalf("record after A deleted: %d %s", code, out)
	}
	code, out, last = r.gate()
	if code != 0 || last != "gate: shipped (pr:#7)" || strings.Count(out, goneNote) != 1 {
		t.Fatalf("ship rerun after A deleted: %d %s", code, out)
	}
}

// --tasks with two tasks on the same gone Base resolves it once: one note, one integration pull request into main.
func TestShipTasksOnAGoneBase(t *testing.T) {
	r := newQueueRig(t, queueShip)
	clone, a := stackOn(t, r.main, r.origin)
	c, d := r.taskOn("C", "c1.txt", "c\n", "A", a), r.taskOn("D", "d1.txt", "d\n", "A", a)
	landA(t, r.main, clone, "merge", nil)
	code, out := horde(t, "ship", "--tasks", c.dir, d.dir)
	if code != 0 || strings.Count(out, goneNote) != 1 {
		t.Fatalf("%d %s", code, out)
	}
	if got := testkit.Read(t, filepath.Join(r.fake, "pr7.base")); got != "main" {
		t.Errorf("integration pull request into %q, want main", got)
	}
}

// Reviewer F1 and silent-failure F1 of 855aae2: a Base branch absent from origin whose merge is not proven (a squash,
// or a branch never pushed) holds the gate's ship for the lead, with the note as the reason.
func TestGateUnprovenGoneBaseStopsForTheLead(t *testing.T) {
	r := newShipGateRig(t, shipOn+"Post-accept paths: docs/**\n")
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.mainDir, "clone", "-q", "--bare", r.mainDir, bare)
	testkit.Git(t, r.mainDir, "remote", "add", "origin", bare)
	clone, a := stackOn(t, r.mainDir, bare)
	testkit.Git(t, r.worktree, "reset", "-q", "--hard", a)
	r.commitInWorktree("b.txt", "b\n", "feat: b")
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA, "Base: A @ "+a, 1))
	r.baseSHA = a
	r.claim(0)
	landA(t, r.mainDir, clone, "none", nil)
	r.answered()
	code, out, last := r.gate()
	want := "gate: lead decides (" + strings.TrimSuffix(unprovenNote, "\n") + "; nothing ships on an unproven base: check that A reached main, then run horde ship " + r.taskDir + " yourself)"
	if code != 3 || last != want || r.shipLog() != "" {
		t.Fatalf("%d %s\nwant %s", code, out, want)
	}
	// reviewer F1 of d553e08: the lead ships by hand, so the clean verdict's notes come with the stop
	if !strings.Contains(out, "gate: note: docs edits after acceptance (docs/**) go in with horde commit ") {
		t.Errorf("no clean notes before the stop:\n%s", out)
	}
}

// A Base branch that was never pushed and whose commit no task holds (lead 2026-12-24): every form of horde ship goes to
// main and says that the merge is not proven; the gate never ships it by itself.
const loneNote = "base: wip is gone from origin; merge into main not proven (a squash?): using main"

func TestShipOnANeverPushedBase(t *testing.T) {
	r := newQueueRig(t, queueShip)
	b := r.taskOn("B", "b.txt", "b\n", "wip", commitFiles(t, r.main, map[string]string{"x.txt": "x\n"}, "not pushed"))
	testkit.Git(t, r.main, "push", "-q", "origin", "task/B")
	testkit.Write(t, filepath.Join(r.fake, "pr7.branch"), "task/B")
	testkit.Write(t, filepath.Join(r.fake, "pr7.base"), "main")
	for _, args := range [][]string{{"ship", "--check", b.dir}, {"ship", "--keep", b.dir, "7"}, {"ship", b.dir}} {
		if code, out := horde(t, args...); code != 0 || strings.Count(out, loneNote+"\n") != 1 {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
}

func TestGateNeverPushedBaseStopsForTheLead(t *testing.T) {
	r := newShipGateRig(t, shipOn)
	bare := filepath.Join(t.TempDir(), "origin.git")
	testkit.Git(t, r.mainDir, "clone", "-q", "--bare", r.mainDir, bare)
	testkit.Git(t, r.mainDir, "remote", "add", "origin", bare)
	wip := r.commitInWorktree("x.txt", "x\n", "not pushed")
	r.commitInWorktree("w.txt", "w\n", "feat: w")
	brief := filepath.Join(r.taskDir, "brief.md")
	testkit.Write(t, brief, strings.Replace(testkit.Read(t, brief), "Base: main @ "+r.baseSHA, "Base: wip @ "+wip, 1))
	r.baseSHA = wip
	r.claim(0)
	r.answered()
	code, out, last := r.gate()
	if code != 3 || !strings.HasPrefix(last, "gate: lead decides ("+loneNote+"; nothing ships on an unproven base: ") || r.shipLog() != "" {
		t.Fatalf("%d %s", code, out)
	}
}

// horde ship opens the pull request into origin's main and, on the next run, takes that open pull request as targeting
// the base; a Base branch deleted without a proven merge goes to main too, with the other note.
func TestShipOnAGoneBase(t *testing.T) {
	for name, c := range map[string]struct{ mode, note string }{"merge": {"merge", goneNote}, "squash": {"squash", goneNote}, "not merged": {"none", unprovenNote}} {
		t.Run(name, func(t *testing.T) {
			r := newQueueRig(t, "echo BOOM; exit 2")
			clone, a := stackOn(t, r.main, r.origin)
			q := r.taskOn("B", "b.txt", "b\n", "A", a)
			landA(t, r.main, clone, c.mode, nil)
			code, out := horde(t, "ship", q.dir)
			if code != 2 || strings.Count(out, c.note) != 1 {
				t.Fatalf("%d %s", code, out)
			}
			if got := testkit.Read(t, filepath.Join(r.fake, "pr7.base")); got != "main" {
				t.Errorf("pull request into %q, want main", got)
			}
			r.profile(queueShip)
			if code, out = horde(t, "ship", q.dir); code != 0 || !strings.Contains(out, "\nDONE\n") || r.ran() != 1 || strings.Count(out, c.note) != 1 {
				t.Fatalf("rerun: %d %s", code, out)
			}
			if _, err := os.Stat(filepath.Join(r.fake, "pr8.branch")); err == nil {
				t.Error("a second pull request was opened")
			}
		})
	}
}
