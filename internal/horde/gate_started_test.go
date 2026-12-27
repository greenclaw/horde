package horde

import (
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// horde gate --record --started: a result counts only for the head its check began on (2026-12-14: the executor
// committed during a long check, and a result of two mixed versions was recorded on the new head).

const startedProfile = shipOn + "Lead checks before ship: smoke, docs\nPost-accept paths: docs/**\n"

// noRecord fails the test when out is not a refusal with every one of want, or a record was written.
func (r *gateRig) noRecord(code int, out string, want ...string) {
	r.t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			r.t.Errorf("no %q in: %s", w, out)
		}
	}
	if code != 1 || !strings.Contains(out, "horde: gate --record: ") {
		r.t.Errorf("not refused: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(r.taskDir, "preship")); err == nil {
		r.t.Error("a refused record wrote preship/")
	}
}

func (r *gateRig) preshipRecord(check string) (rec gate.PreshipRecord) {
	r.t.Helper()
	if err := json.Unmarshal([]byte(testkit.Read(r.t, filepath.Join(r.taskDir, "preship", check+".json"))), &rec); err != nil {
		r.t.Fatal(err)
	}
	return rec
}

func TestRecordStartedTreeMovedDuringTheCheck(t *testing.T) {
	r := newShipGateRig(t, startedProfile)
	started := r.headSHA
	r.commitFiles("feat: c", "c.go")
	r.claim(3 * time.Second)
	code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", started)
	r.noRecord(code, out, started[:7], r.headSHA[:7], "run the check again")
	if code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", r.headSHA[:7]); code != 0 {
		t.Fatalf("begun on the new head: %d %s", code, out)
	}
	if rec := r.preshipRecord("smoke"); rec.Head != r.headSHA || rec.Started != r.headSHA || rec.MadeOn != r.headSHA {
		t.Errorf("%+v", rec)
	}
}

// Docs-only commits during the check: a pass and a fail both stand, the check docs does not.
func TestRecordStartedDocsOnlyCommitBetween(t *testing.T) {
	for _, c := range []struct {
		check, result string
		ok            bool
	}{{"smoke", "pass", true}, {"smoke", "fail", true}, {"docs", "pass", false}, {"docs", "fail", false}} {
		t.Run(c.check+" "+c.result, func(t *testing.T) {
			r := newShipGateRig(t, startedProfile)
			started := r.headSHA
			r.commitFiles("docs: a", "docs/a.md")
			r.claim(3 * time.Second)
			code, out := r.recordFrom(c.check, c.result, "notes\n", "--started", started)
			if !c.ok {
				r.noRecord(code, out, started[:7], r.headSHA[:7], "run the check again")
				return
			}
			if code != 0 {
				t.Fatalf("%d %s", code, out)
			}
			if rec := r.preshipRecord(c.check); rec.Head != r.headSHA || rec.Started != started {
				t.Errorf("%+v", rec)
			}
		})
	}
}

// On the tip of the lead's own docs commit the start is compared with the tip, not with the claimed head the pass is
// stored on: the check docs begun on the claimed head never saw those docs.
func TestRecordStartedOnThePostAcceptTip(t *testing.T) {
	r := newShipGateRig(t, startedProfile)
	tip := r.hordeCommit("docs/a.md") // r.headSHA stays the claimed head
	code, out := r.recordFrom("docs", "pass", "ok\n", "--started", r.headSHA)
	r.noRecord(code, out, r.headSHA[:7], tip[:7], "run the check again")
	if code, out := r.recordFrom("docs", "pass", "ok\n", "--started", tip); code != 0 {
		t.Fatalf("begun on the tip: %d %s", code, out)
	}
	if rec := r.preshipRecord("docs"); rec.Head != r.headSHA || rec.Started != tip {
		t.Errorf("%+v", rec)
	}
	if code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", r.headSHA); code != 0 {
		t.Fatalf("a smoke pass begun on the claimed head: %d %s", code, out)
	}
}

// A regenerated merge is another head: a check begun on the claimed head did not run on it.
func TestRecordStartedOnARegeneratedMerge(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke\nPost-accept paths: docs/**\n")
	claimed := r.headSHA
	code, out, last := r.gate()
	merge := r.treeHead()
	if code != 3 || merge == claimed || !strings.HasSuffix(last, " --started "+merge[:7]+")") {
		t.Fatalf("%d %s", code, out)
	}
	code, out = r.recordFrom("smoke", "pass", "ok\n", "--started", claimed)
	r.noRecord(code, out, claimed[:7], merge[:7], "run the check again")
	if code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", merge[:7]); code != 0 {
		t.Fatalf("begun on the merge: %d %s", code, out)
	}
	if rec := r.preshipRecord("smoke"); rec.Head != claimed || rec.MadeOn != merge || rec.Started != merge {
		t.Errorf("%+v", rec)
	}
}

func TestRecordStartedRefusals(t *testing.T) {
	r := newShipGateRig(t, startedProfile)
	code, out := r.recordFrom("smoke", "pass", "ok\n")
	r.noRecord(code, out, "--started", "git -C "+r.worktree+" rev-parse --short HEAD", "before the check starts")
	if strings.Contains(out, r.headSHA[:7]) {
		t.Errorf("the refusal shows the head to copy: %s", out)
	}
	testkit.Git(t, r.worktree, "branch", "abcdef1") // a ref is no sha, also when it is spelled as one
	for _, sha := range []string{"0123456789", strings.Repeat("0", 39) + "1", r.headSHA[:6], "HEAD", "abcdef1", "--all", ""} {
		code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", sha)
		r.noRecord(code, out, "--started")
	}
	for _, args := range [][]string{{"--started"}, {"--begun", r.headSHA}, {"--started", r.headSHA, "x"}} {
		if code, out := r.recordFrom("smoke", "pass", "ok\n", args...); code != 64 || !strings.Contains(out, "usage: horde gate --record") {
			t.Errorf("%q: %d %s", args, code, out)
		}
	}
}

// The check ran on code that is in no commit, though HEAD is the claimed head.
func TestRecordStartedDirtyTree(t *testing.T) {
	r := newShipGateRig(t, startedProfile)
	testkit.Write(t, filepath.Join(r.worktree, ".gitignore"), "*.log\n")
	testkit.Git(t, r.worktree, "add", ".gitignore")
	r.commitFiles("chore: ignore")
	r.claim(3 * time.Second)
	testkit.Write(t, filepath.Join(r.worktree, "run.log"), "ignored\n")
	for _, f := range []string{"b.txt", "n1.go", "n2.go", "n3.go"} { // b.txt is tracked
		testkit.Write(t, filepath.Join(r.worktree, f), "edit\n")
	}
	code, out := r.record("smoke", "pass", "ok\n")
	r.noRecord(code, out, "b.txt, n1.go, n2.go and 1 more", "once the tree is clean, run the check again")
	if strings.Contains(out, "claimed head") { // the tree may rightly be at a post-accept tip or a regenerated merge
		t.Errorf("the refusal names a head: %s", out)
	}
	for _, f := range []string{"n1.go", "n2.go", "n3.go"} {
		if err := os.Remove(filepath.Join(r.worktree, f)); err != nil {
			t.Fatal(err)
		}
	}
	code, out = r.record("smoke", "pass", "ok\n")
	r.noRecord(code, out, "(b.txt)")
	testkit.Git(t, r.worktree, "checkout", "-q", "b.txt")
	if code, out := r.record("smoke", "pass", "ok\n"); code != 0 {
		t.Fatalf("clean but for an ignored file: %d %s", code, out)
	}
}

// A fail begun before the lead's docs commit replaces the older pass from the same head: the gate sends it as a fix
// round instead of shipping over it.
func TestRecordStartedFailOverAnOlderPass(t *testing.T) {
	for _, reclaim := range []bool{false, true} {
		t.Run(map[bool]string{false: "tip", true: "new claim"}[reclaim], func(t *testing.T) {
			r := newShipGateRig(t, shipOn+"Lead checks before ship: smoke\nPost-accept paths: docs/**\n")
			r.setBrief("session", "none")
			r.answered()
			started := r.headSHA
			r.mustRecord("smoke", "pass", "ok\n")
			if reclaim {
				r.commitFiles("docs: a", "docs/a.md")
				r.claim(3 * time.Second)
			} else {
				r.hordeCommit("docs/a.md")
			}
			if code, out := r.recordFrom("smoke", "fail", "500 on /orders\n", "--started", started); code != 0 {
				t.Fatalf("%d %s", code, out)
			}
			if rec := r.preshipRecord("smoke"); rec.Result != "fail" || rec.Head != r.treeHead() || rec.Started != started {
				t.Errorf("%+v", rec)
			}
			if code, out, last := r.gate(); code != 0 || last != "gate: fix round 1 sent (1 findings)" || r.shipLog() != "" {
				t.Fatalf("%d %s", code, out)
			}
		})
	}
}

// A changed submodule is uncommitted work also when the repository's config or .gitmodules tells git to ignore it.
func TestRecordStartedDirtySubmodule(t *testing.T) {
	gitIdentity(t)
	r := newShipGateRig(t, startedProfile)
	sub := filepath.Join(r.worktree, "sub")
	testkit.Git(t, r.worktree, "init", "-q", sub)
	testkit.Write(t, filepath.Join(sub, "s.txt"), "s\n")
	testkit.Git(t, sub, "add", ".")
	testkit.Git(t, sub, "commit", "-q", "-m", "s")
	testkit.Write(t, filepath.Join(r.worktree, ".gitmodules"), "[submodule \"sub\"]\n\tpath = sub\n\turl = ./sub\n\tignore = all\n")
	testkit.Git(t, r.worktree, "add", "-f", ".gitmodules", "sub")
	testkit.Git(t, r.worktree, "commit", "-q", "-m", "feat: sub")
	testkit.Git(t, r.worktree, "config", "diff.ignoreSubmodules", "all")
	r.headSHA = r.treeHead()
	r.claim(3 * time.Second)
	testkit.Write(t, filepath.Join(sub, "s.txt"), "edit\n")
	code, out := r.record("smoke", "pass", "ok\n")
	r.noRecord(code, out, "(sub)")
	testkit.Git(t, sub, "checkout", "-q", "s.txt")
	if code, out := r.record("smoke", "pass", "ok\n"); code != 0 {
		t.Fatalf("clean submodule: %d %s", code, out)
	}
}

// git status only warns about a directory it cannot read and exits 0: that tree is not known to be clean.
func TestRecordStartedUnreadableDirectory(t *testing.T) {
	r := newShipGateRig(t, startedProfile)
	dir := filepath.Join(r.worktree, "locked")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "n.go"), "x\n")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	code, out := r.record("smoke", "pass", "ok\n")
	r.noRecord(code, out, "cannot tell", "locked")
}

// The sha the gate prints is long enough to be the only one: here another commit shares its first 7 characters.
func TestRecordStartedPrintedShaIsUnambiguous(t *testing.T) {
	r := newShipGateRig(t, "Ship command: make ship\nLead checks before ship: smoke\n")
	r.setBrief("session", "none")
	base, _, _ := strings.Cut(testkit.Git(t, r.worktree, "cat-file", "commit", "HEAD"), "\n\n")
	seen, pair := map[string]string{}, [2]string{}
	for i := 0; pair[0] == ""; i++ { // a birthday search: some 16000 commits for 28 bits
		body := base + "\n\ntwin " + strconv.Itoa(i) + "\n"
		sha := fmt.Sprintf("%x", sha1.Sum([]byte("commit "+strconv.Itoa(len(body))+"\x00"+body)))
		if other, ok := seen[sha[:7]]; ok {
			pair = [2]string{other, body}
		}
		seen[sha[:7]] = body
	}
	for _, body := range pair {
		f := filepath.Join(t.TempDir(), "commit")
		testkit.Write(t, f, body)
		r.headSHA = testkit.Git(t, r.worktree, "hash-object", "-t", "commit", "-w", f)
	}
	testkit.Git(t, r.worktree, "reset", "-q", "--hard", r.headSHA)
	r.claim(0)
	r.answered()
	code, out, last := r.gate()
	_, printed, ok := strings.Cut(strings.TrimSuffix(last, ")"), " --started ")
	if code != 3 || !ok || len(printed) < 8 || !strings.HasPrefix(r.headSHA, printed) {
		t.Fatalf("%q: %d %s", printed, code, out)
	}
	if code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", r.headSHA[:7]); code != 1 || !strings.Contains(out, "ambiguous") {
		t.Errorf("7 characters: %d %s", code, out)
	}
	if code, out := r.recordFrom("smoke", "pass", "ok\n", "--started", strings.ToUpper(printed)); code != 0 {
		t.Errorf("the printed sha in upper case: %d %s", code, out)
	}
}

// A refused fail writes nothing, so an older pass may still count: the refusal says so, and only then.
func TestRecordStartedRefusedFailNamesTheOlderPass(t *testing.T) {
	r, _ := newRegenRig(t, regenScript, map[string]string{"gen.txt": "base\n"}, "Lead checks before ship: smoke, docs\n")
	claimed := r.headSHA
	r.mustRecord("smoke", "pass", "ok\n")
	if code, out, last := r.gate(); code != 3 || !strings.HasPrefix(last, "gate: lead decides (lead check docs on ") || r.treeHead() == claimed {
		t.Fatalf("%d %s", code, out)
	}
	const older = "an earlier pass of smoke, on "
	for result, want := range map[string]bool{"fail": true, "pass": false} {
		code, out := r.recordFrom("smoke", result, "500\n", "--started", claimed)
		if code != 1 || strings.Contains(out, older+claimed[:7]+", is still on record and may count") != want {
			t.Errorf("%s: %d %s", result, code, out)
		}
	}
	if code, out := r.recordFrom("docs", "fail", "stale\n", "--started", claimed); code != 1 || strings.Contains(out, "an earlier pass") {
		t.Errorf("no older pass: %d %s", code, out)
	}
	if rec := r.preshipRecord("smoke"); rec.Result != "pass" || rec.Head != claimed {
		t.Errorf("%+v", rec)
	}
}
