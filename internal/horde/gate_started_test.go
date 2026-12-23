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
	if rec := r.preshipRecord("smoke"); rec.Head != r.headSHA || rec.Started != r.headSHA || rec.MadeOn != "" {
		t.Errorf("%+v", rec)
	}
}

// Docs-only commits during the check: a pass stands as passCarries lets it, a fail and the check docs do not.
func TestRecordStartedDocsOnlyCommitBetween(t *testing.T) {
	for _, c := range []struct {
		check, result string
		ok            bool
	}{{"smoke", "pass", true}, {"smoke", "fail", false}, {"docs", "pass", false}} {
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
	r.noRecord(code, out, "b.txt, n1.go, n2.go and 1 more", "run the check again")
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
