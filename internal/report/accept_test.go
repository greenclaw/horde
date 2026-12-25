package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// oldReport is a report of the form before 2026-12-25, with stages, done_when and changed_files: still valid.
const oldReport = `{"task_id": "T1", "status": "success", "summary": "done",
 "stages": [{"name": "implement", "status": "done"}],
 "done_when": [{"check": "works", "kind": "behaviour", "result": "pass", "evidence": "ok"}],
 "changed_files": ["a.txt"],
 "decisions_made": [], "deviations": [], "shared_file_requests": [], "residual_risk": [], "lessons": []}`

// acceptRig is an accepted claim of an old-form report on the head of a tree whose profile has Post-accept paths docs/**.
// The claim is an hour old, every file older; claim records it again for the tree as it is (dirty when git says so).
type acceptRig struct {
	t             *testing.T
	tree, taskDir string
	claimed, old  time.Time
}

func newAcceptRig(t *testing.T) *acceptRig {
	t.Helper()
	mainDir, wt := testkit.Repo(t)
	r := &acceptRig{t: t, tree: wt, taskDir: filepath.Join(mainDir, ".horde", "tasks", "T1"),
		claimed: time.Now().Add(-time.Hour), old: time.Now().Add(-2 * time.Hour)}
	if err := os.MkdirAll(r.taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := testkit.Git(t, wt, "rev-parse", "HEAD")
	testkit.Write(t, filepath.Join(r.taskDir, "brief.md"), "# Task T1\nBase: main @ "+base+"\n\n## Stage owners\nImplement: executor\n\n## Done when\n- Behaviour: works\n")
	testkit.Write(t, filepath.Join(r.taskDir, "report.json"), oldReport)
	testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), "Post-accept paths: docs/**\n")
	r.put("a.txt", "work\n", r.old)
	r.put("b.txt", "work\n", r.old)
	r.put("docs/x.md", "x\n", r.old)
	r.commit("work")
	r.claim()
	return r
}

func (r *acceptRig) put(rel, content string, at time.Time) {
	r.t.Helper()
	p := filepath.Join(r.tree, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, p, content)
	if err := os.Chtimes(p, at, at); err != nil {
		r.t.Fatal(err)
	}
}

func (r *acceptRig) commit(msg string) {
	r.t.Helper()
	testkit.Git(r.t, r.tree, "add", "-A")
	testkit.Git(r.t, r.tree, "commit", "-q", "--allow-empty", "-m", msg)
}

func (r *acceptRig) claim() {
	r.t.Helper()
	r.record(StopCheck{Tree: r.tree, Head: testkit.Git(r.t, r.tree, "rev-parse", "HEAD"), Dirty: testkit.Git(r.t, r.tree, "status", "--porcelain") != ""})
}

func (r *acceptRig) record(sc StopCheck) {
	r.t.Helper()
	sc.OK, sc.CheckedAt, sc.ReportSHA256 = true, r.claimed.Format(time.RFC3339Nano), FileSum(filepath.Join(r.taskDir, "report.json"))
	data, err := json.Marshal(sc)
	if err != nil {
		r.t.Fatal(err)
	}
	testkit.Write(r.t, filepath.Join(r.taskDir, "stop-check.json"), string(data))
}

func (r *acceptRig) accept() (code int, out, errb string) {
	r.t.Helper()
	var o, e strings.Builder
	code = RunReport([]string{"check", r.taskDir, "--accept"}, nil, &o, &e)
	return code, o.String(), e.String()
}

func TestAcceptAsksGitWhetherTheTreeMoved(t *testing.T) {
	now := time.Now()
	const again = "the executor must claim completion again"
	for _, c := range []struct {
		name string
		do   func(r *acceptRig)
		want []string // of the refusal; none: accepted
	}{
		{"nothing changed", func(r *acceptRig) {}, nil},
		{"an identical rewrite", func(r *acceptRig) { r.put("a.txt", "work\n", now) }, nil},
		{"a new commit", func(r *acceptRig) { r.put("a.txt", "more\n", now); r.commit("more") }, []string{"HEAD", again}},
		{"an empty commit, no Post-accept paths", func(r *acceptRig) {
			testkit.Write(r.t, filepath.Join(r.taskDir, "..", "..", "profile.md"), "Post-accept paths: none\n")
			r.commit("empty")
		}, []string{"HEAD", again}},
		{"an empty commit", func(r *acceptRig) { r.commit("empty") }, nil}, // touches nothing outside them, as horde gate reads it
		{"a commit of files with old times", func(r *acceptRig) { r.put("a.txt", "more work\n", r.old); r.commit("more") }, []string{"HEAD", again}},
		{"an uncommitted edit", func(r *acceptRig) { r.put("a.txt", "more\n", now) }, []string{"a.txt", again}},
		{"a new file no report lists", func(r *acceptRig) { r.put("pkg/new.go", "x\n", now) }, []string{"pkg/new.go", again}},
		{"a deleted file", func(r *acceptRig) {
			if err := os.Remove(filepath.Join(r.tree, "b.txt")); err != nil {
				r.t.Fatal(err)
			}
		}, []string{"b.txt", again}},
		{"a commit of a Post-accept path", func(r *acceptRig) { r.put("docs/x.md", "more\n", now); r.commit("docs") }, nil},
		{"a commit of a Post-accept path and code", func(r *acceptRig) {
			r.put("docs/x.md", "more\n", now)
			r.put("a.txt", "more\n", now)
			r.commit("both")
		}, []string{"HEAD", again}},
		{"an uncommitted edit of a Post-accept path", func(r *acceptRig) { r.put("docs/x.md", "more\n", now) }, []string{"docs/x.md", "commit it with horde commit"}},
		{"an uncommitted edit of a Post-accept path and code", func(r *acceptRig) {
			r.put("docs/x.md", "more\n", now)
			r.put("a.txt", "more\n", now)
		}, []string{"a.txt", again}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAcceptRig(t)
			c.do(r)
			r.check(c.want)
		})
	}
}

func (r *acceptRig) check(want []string) {
	r.t.Helper()
	code, out, errb := r.accept()
	if len(want) == 0 {
		if code != 0 || strings.TrimSpace(out) != "ok, status: success" {
			r.t.Fatalf("want accepted: %d %s%s", code, out, errb)
		}
		return
	}
	for _, w := range want {
		if code != 1 || !strings.Contains(out, w) {
			r.t.Fatalf("want a refusal with %q: %d %s%s", w, code, out, errb)
		}
	}
}

// A claim on a dirty tree (Commit: none): the files git names are dated against the claim.
func TestAcceptDatesTheFilesOfADirtyClaim(t *testing.T) {
	now := time.Now()
	const again = "the executor must claim completion again"
	for _, c := range []struct {
		name string
		do   func(r *acceptRig)
		want []string
	}{
		{"nothing changed", func(r *acceptRig) {}, nil},
		{"a clean file rewritten alike", func(r *acceptRig) { r.put("b.txt", "work\n", now) }, nil},
		{"a dirty file edited", func(r *acceptRig) { r.put("a.txt", "later\n", now) }, []string{"a.txt", again}},
		{"a file inside the new directory edited", func(r *acceptRig) {
			r.put("new/one.go", "later\n", now)
			if err := os.Chtimes(filepath.Join(r.tree, "new"), r.old, r.old); err != nil {
				r.t.Fatal(err)
			}
		}, []string{"new/one.go", again}},
		{"a clean file edited", func(r *acceptRig) { r.put("b.txt", "later\n", now) }, []string{"b.txt", again}},
		{"a commit", func(r *acceptRig) { r.commit("later") }, []string{"HEAD", again}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAcceptRig(t)
			r.put("a.txt", "dirty\n", r.old)
			r.put("new/one.go", "dirty\n", r.old)
			r.claim()
			c.do(r)
			r.check(c.want)
		})
	}
}

// Without a readable time of the claim nothing in a dirty tree can be dated: refused.
func TestAcceptRefusesADirtyClaimWithoutAReadableTime(t *testing.T) {
	r := newAcceptRig(t)
	r.put("a.txt", "dirty\n", r.old)
	r.claim()
	r.check(nil)
	p := filepath.Join(r.taskDir, "stop-check.json")
	good, at := testkit.Read(t, p), `"checked_at":"`+r.claimed.Format(time.RFC3339Nano)+`",`
	for _, bad := range []string{"", `"checked_at":"",`, `"checked_at":"yesterday",`} {
		sc := strings.Replace(good, at, bad, 1)
		if sc == good {
			t.Fatalf("no %s in %s", at, good)
		}
		testkit.Write(t, p, sc)
		r.check([]string{"checked_at", "is no time", "the executor must claim completion again"})
	}
}

// A commit git cannot read on the way from the claimed head: the refusal names the git call and asks for no new claim.
func TestAcceptNamesAGitFailureBetweenTheHeads(t *testing.T) {
	r := newAcceptRig(t)
	r.put("docs/x.md", "one\n", time.Now())
	r.commit("docs one")
	lost := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	r.put("docs/x.md", "two\n", time.Now())
	r.commit("docs two")
	r.check(nil)
	object := testkit.Git(t, r.tree, "rev-parse", "--path-format=absolute", "--git-path", "objects/"+lost[:2]+"/"+lost[2:])
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	r.check([]string{"cannot be told", "git -C " + r.tree + " log", lost})
	if _, out, _ := r.accept(); strings.Contains(out, "claim completion again") {
		t.Errorf("a new claim would not help: %s", out)
	}
}

// What git cannot answer refuses and names the call; a tree that is gone is a note.
func TestAcceptWithoutAnAnswerFromGit(t *testing.T) {
	r := newAcceptRig(t)
	head := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	r.record(StopCheck{Tree: t.TempDir(), Head: head})
	r.check([]string{"git ", "rev-parse"})
	r.record(StopCheck{Tree: filepath.Join(r.tree, "docs"), Head: head}) // a plain directory inside a checkout
	r.check([]string{"is not the root of a git checkout"})
	r.record(StopCheck{Tree: r.tree})
	r.check([]string{"names no head or no tree"})
	r.record(StopCheck{Head: head})
	r.check([]string{"names no head or no tree"})
	gone := filepath.Join(r.tree, "gone")
	r.record(StopCheck{Tree: gone, Head: head})
	if code, out, errb := r.accept(); code != 0 || !strings.Contains(errb, "note: the tree "+gone+" that the stop check used no longer exists") {
		t.Fatalf("a gone tree: %d %s%s", code, out, errb)
	}
}

// The profile's line may be indented or a list item.
func TestAcceptReadsAnIndentedPostAcceptLine(t *testing.T) {
	for _, prefix := range []string{"- ", "  ", "  * "} {
		r := newAcceptRig(t)
		testkit.Write(t, filepath.Join(r.taskDir, "..", "..", "profile.md"), prefix+"Post-accept paths: docs/**\n")
		r.put("docs/x.md", "more\n", time.Now())
		r.commit("docs")
		r.check(nil)
	}
}

// Accept, horde gate's part, judges the claim and leaves the tree to the caller; AcceptCheck is the part ship and commit take.
func TestAcceptLeavesTheTreeToItsCaller(t *testing.T) {
	r := newAcceptRig(t)
	head := testkit.Git(t, r.tree, "rev-parse", "HEAD")
	r.put("a.txt", "more\n", time.Now())
	r.commit("more")
	var out strings.Builder
	if sc, code := Accept(r.taskDir, &out); code != 0 || sc.Head != head || strings.TrimSpace(out.String()) != "ok, status: success" {
		t.Fatalf("code=%d sc=%+v out=%q", code, sc, out.String())
	}
	report := filepath.Join(r.taskDir, "report.json")
	for name, c := range map[string]struct {
		do   func(sc *StopCheck)
		want string
	}{
		"gave up": {func(sc *StopCheck) { sc.GaveUp, sc.Problems = true, []string{"boom"} }, "gave up after three identical refusals, so the work was never accepted; its problems:\n- boom"},
		"not ok":  {func(sc *StopCheck) { sc.OK = false }, "did not pass"},
		"changed": {func(sc *StopCheck) { sc.ReportSHA256 = "deadbeef" }, "report.json changed after the stop check"},
		"blocked": {func(sc *StopCheck) {
			testkit.Write(t, report, strings.Replace(oldReport, `"success"`, `"blocked"`, 1))
			sc.ReportSHA256 = FileSum(report)
		}, "not accepted: the executor reports status blocked"},
	} {
		testkit.Write(t, report, oldReport)
		sc := StopCheck{OK: true, CheckedAt: r.claimed.Format(time.RFC3339Nano), ReportSHA256: FileSum(report), Tree: r.tree, Head: head}
		c.do(&sc)
		testkit.Write(t, filepath.Join(r.taskDir, "stop-check.json"), testkit.JsonLine(t, sc))
		out.Reset()
		if _, code := Accept(r.taskDir, &out); code != 1 || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: code=%d out=%q want=%q", name, code, out.String(), c.want)
		}
	}
	if err := os.Remove(filepath.Join(r.taskDir, "stop-check.json")); err != nil {
		t.Fatal(err)
	}
	if _, why := AcceptCheck(r.taskDir); len(why) != 1 || !strings.Contains(why[0], `its last message must hold the line "Report: `+report+`"`) {
		t.Errorf("no claim: %q", why)
	}
}

// git only warns about a directory it may not read and exits 0: what is in it is unknown, so the tree is not called clean.
// The refusal names the directory and asks for no new claim, which would not help.
func TestAcceptNamesWhatGitCannotRead(t *testing.T) {
	r := newAcceptRig(t)
	dir := filepath.Join(r.tree, "closed")
	if err := os.Mkdir(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	var out, errb strings.Builder
	if code := RunReport([]string{"check", "--accept", r.taskDir}, nil, &out, &errb); code != 1 || !strings.Contains(out.String(), "closed/") || strings.Contains(out.String(), "claim completion again") {
		t.Errorf("%d %s%s", code, out.String(), errb.String())
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.check(nil) // readable again: the same claim stands
}
