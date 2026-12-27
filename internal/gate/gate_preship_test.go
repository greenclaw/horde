package gate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/report"
	"github.com/greenclaw/horde/internal/testkit"
)

// preshipDir is a task dir in a fresh repository whose profile has profile and whose brief has owner as Live smoke.
func preshipDir(t *testing.T, profile, owner string) string {
	t.Helper()
	main, _ := testkit.Repo(t)
	dir := filepath.Join(main, ".horde", "tasks", "T-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(main, ".horde", "profile.md"), profile)
	testkit.Write(t, filepath.Join(dir, "brief.md"), devBrief(owner, "open /a"))
	return dir
}

func TestLeadChecks(t *testing.T) {
	for _, c := range []struct {
		name, profile, owner string
		want                 []string
		err                  string
	}{
		{"none", "Lead checks before ship: none\n", "lead after integration", nil, ""},
		{"synced default", "Lead checks before ship: TODO (default: none <!-- x -->)\n", "executor", nil, ""},
		{"no key", "Ship command: x\n", "", nil, ""},
		{"list, duplicates dropped", "Lead checks before ship: docs, smoke,docs <!-- c -->\n", "executor", []string{"docs", "smoke"}, ""},
		{"owner adds smoke", "Lead checks before ship: docs\n", "lead before ship", []string{"docs", "smoke"}, ""},
		{"owner, smoke listed", "Lead checks before ship: smoke, docs\n", "lead before ship", []string{"smoke", "docs"}, ""},
		{"bad name", "Lead checks before ship: Smoke Test\n", "executor", nil, "a check name is [a-z0-9-]+"},
		{"path in a name", "Lead checks before ship: ../x\n", "executor", nil, "a check name is [a-z0-9-]+"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := leadChecks(preshipDir(t, c.profile, c.owner))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("%v %v", got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, c.want) {
				t.Fatalf("%v %v, want %v", got, err, c.want)
			}
		})
	}
}

func TestLeadFinding(t *testing.T) {
	for check, want := range map[string]string{
		"smoke":   "- [smoke] 500 on /a\n  stack\n",
		"docs":    "- [docs] 500 on /a\n  stack\n",
		"lint-ui": "- [check] lint-ui: 500 on /a\n  stack\n",
	} {
		if got := leadFinding(check, "\n500 on /a\r\nstack\n\n"); got != want {
			t.Errorf("%s: %q, want %q", check, got, want)
		}
	}
	if got := leadFinding("docs", " \n"); got != "- [docs] failed (the lead's notes are empty)\n" {
		t.Errorf("%q", got)
	}
	if n := roundFindings(LeadCheckRoundHeader + leadFinding("smoke", "a") + leadFinding("x", "b")); n != 2 {
		t.Errorf("roundFindings: %d", n)
	}
}

// A Live smoke owner "lead before ship": the dev-review-gate call's smoke is pass only on the lead's pass on the head.
func TestSmokeResultLeadBeforeShip(t *testing.T) {
	dir := preshipDir(t, "", "lead before ship")
	head := strings.Repeat("a", 40)
	testkit.Write(t, filepath.Join(dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{OK: true, Head: head}))
	if got := smokeResult(dir, nil); got != "pending" {
		t.Errorf("no record: %s", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "preship"), 0o700); err != nil {
		t.Fatal(err)
	}
	for rec, want := range map[PreshipRecord]string{
		{Check: "smoke", Result: "pass", Head: head}:  "pass",
		{Check: "smoke", Result: "pass", Head: "old"}: "pending",
		{Check: "smoke", Result: "fail", Head: head}:  "pending",
	} {
		testkit.Write(t, filepath.Join(dir, "preship", "smoke.json"), testkit.JsonLine(t, rec))
		if got := smokeResult(dir, nil); got != want {
			t.Errorf("%+v: %s, want %s", rec, got, want)
		}
	}
	if got := smokeTiming(dir); !strings.Contains(got, "before ship") {
		t.Errorf("timing: %s", got)
	}
	testkit.Write(t, filepath.Join(dir, "brief.md"), devBrief("lead after integration", "none"))
	if got := smokeTiming(dir); got != "the smoke runs after integration" {
		t.Errorf("timing: %s", got)
	}
}

// A comment is no part of a Smoke bullet: neither its checks nor the text the lead is shown hold it.
func TestSmokeBulletWithAComment(t *testing.T) {
	for bullet, want := range map[string]string{
		"Smoke: `run.sh` <!-- e.g. `x` --> and `b.sh`": "`run.sh`   and `b.sh`",
		"Smoke: open the page <!-- on the stand":       "open the page",
		"<!-- c --> Smoke: `grep '<!--' x`":            "`grep '<!--' x`",
		"Smoke: <!-- c --> none":                       "",
	} {
		brief := "## Stage owners\nLive smoke: executor\n\n## Done when\n- " + bullet + "\n"
		if _, got := briefSmoke([]byte(brief)); strings.Join(got, "; ") != want {
			t.Errorf("%q: %q, want %q", bullet, got, want)
		}
	}
}

// The dev-review-gate call takes the smoke the gate would carry: a pass before docs-only commits, not before code,
// and not a pass whose made_on names a dropped regenerated merge.
func TestSmokeResultCarried(t *testing.T) {
	dir := preshipDir(t, "", "lead before ship")
	tree := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
	made := testkit.Git(t, tree, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(dir, "preship"), 0o700); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "preship", "smoke.json"), testkit.JsonLine(t, PreshipRecord{Check: "smoke", Result: "pass", Head: made}))
	for _, c := range []struct{ file, want string }{{"docs/a.md", "pass"}, {"c.go", "pending"}} {
		if err := os.MkdirAll(filepath.Join(tree, filepath.Dir(c.file)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(tree, c.file), "x\n")
		testkit.Git(t, tree, "add", c.file)
		testkit.Git(t, tree, "commit", "-q", "-m", c.file)
		testkit.Write(t, filepath.Join(dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{OK: true, Tree: tree, Head: testkit.Git(t, tree, "rev-parse", "HEAD")}))
		if got := smokeResult(dir, []string{"docs/**"}); got != c.want {
			t.Errorf("after %s: %s, want %s", c.file, got, c.want)
		}
	}
	// A smoke pass made on a regenerated merge must not report "pass" when the merge is dropped and HEAD is back at claimed.
	claimed := testkit.Git(t, tree, "rev-parse", "HEAD")
	testkit.Git(t, tree, "checkout", "-q", "-b", "other", made)
	testkit.Write(t, filepath.Join(tree, "o.go"), "o\n")
	testkit.Git(t, tree, "add", "o.go")
	testkit.Git(t, tree, "commit", "-q", "-m", "other")
	testkit.Git(t, tree, "checkout", "-q", "-")
	testkit.Git(t, tree, "merge", "-q", "--no-ff", "-m", "regen merge", "other")
	merge := testkit.Git(t, tree, "rev-parse", "HEAD")
	testkit.Git(t, tree, "reset", "-q", "--hard", claimed)
	testkit.Write(t, filepath.Join(dir, "preship", "smoke.json"), testkit.JsonLine(t, PreshipRecord{Check: "smoke", Result: "pass", Head: claimed, MadeOn: merge}))
	testkit.Write(t, filepath.Join(dir, "stop-check.json"), testkit.JsonLine(t, report.StopCheck{OK: true, Tree: tree, Head: claimed}))
	if got := smokeResult(dir, []string{"docs/**"}); got != "pending" {
		t.Errorf("dropped regen merge: %s, want pending", got)
	}
}

// A pass is judged from the head the check ran on, not the one its record was moved to or stored under.
func TestPassCarriesFromTheHeadItRanOn(t *testing.T) {
	_, tree := testkit.Repo(t)
	commit := func(file string) string {
		if err := os.MkdirAll(filepath.Join(tree, filepath.Dir(file)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(tree, file), file+"\n")
		testkit.Git(t, tree, "add", file)
		testkit.Git(t, tree, "commit", "-q", "-m", file)
		return testkit.Git(t, tree, "rev-parse", "HEAD")
	}
	start := testkit.Git(t, tree, "rev-parse", "HEAD")
	a := commit("a.go")
	docs := commit("docs/a.md")
	testkit.Git(t, tree, "checkout", "-q", "--detach", start)
	commit("base.go")
	testkit.Git(t, tree, "merge", "-q", "--no-ff", "-m", "merge", a)
	merge := testkit.Git(t, tree, "rev-parse", "HEAD")
	mergeDocs := commit("docs/b.md")
	for _, c := range []struct {
		name, head, madeOn, claimed string
		want                        bool
	}{
		{"a failed ship moved it, the executor went back", docs, a, a, true},
		{"ran on the merge, claimed off the old head", a, merge, docs, false},
		{"ran on the merge, claimed on it", a, merge, mergeDocs, true},
	} {
		if got := passCarries(tree, "smoke", PreshipRecord{Result: "pass", Head: c.head, MadeOn: c.madeOn}, c.claimed, []string{"docs/**"}); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// horde ship's own commands judge a record by the gate's rule: on the head, on the claimed head of a base merge, or carried.
func TestLeadCheckRefusals(t *testing.T) {
	dir := preshipDir(t, "Lead checks before ship: docs\n", "executor")
	tree := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
	claimed, head := testkit.Git(t, tree, "rev-parse", "HEAD"), strings.Repeat("b", 40)
	if err := os.MkdirAll(filepath.Join(dir, "preship"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		result, on, claimed string
		merged, ok          bool
	}{
		{"pass", head, claimed, false, true},
		{"fail", head, claimed, false, false},
		{"pass", claimed, claimed, true, true},
		{"fail", claimed, claimed, true, false},
		{"pass", claimed, claimed, false, false},
		{"pass", claimed, "", true, false},
		{"", "", "", true, false},
	} {
		testkit.Write(t, filepath.Join(dir, "preship", "docs.json"), testkit.JsonLine(t, PreshipRecord{Check: "docs", Result: c.result, Head: c.on}))
		if got, _ := LeadCheckRefusals(dir, tree, c.claimed, head, c.merged, nil); (len(got) == 0) != c.ok {
			t.Errorf("%+v: %q", c, got)
		}
	}
	testkit.Write(t, filepath.Join(dir, "preship", "docs.json"), "not json")
	if got, _ := LeadCheckRefusals(dir, tree, head, head, false, nil); len(got) != 1 || !strings.Contains(got[0], "preship/docs.json") {
		t.Errorf("unreadable record: %q", got)
	}
}

// A smoke pass on the claimed head or on a Post-accept docs tip still carries when horde ship calls LeadCheckRefusals
// with merged=false after both a base merge and a Post-accept docs commit (internal/ship/ship.go:637), or when the docs
// tip is dropped back to the claimed head.
func TestLeadCheckRefusalsBaseMergePlusDocs(t *testing.T) {
	dir := preshipDir(t, "Lead checks before ship: smoke\nPost-accept paths: docs/**\n", "executor")
	tree := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
	base := testkit.Git(t, tree, "rev-parse", "HEAD")
	commit := func(file string) string {
		if err := os.MkdirAll(filepath.Join(tree, filepath.Dir(file)), 0o755); err != nil {
			t.Fatal(err)
		}
		testkit.Write(t, filepath.Join(tree, file), file+"\n")
		testkit.Git(t, tree, "add", file)
		testkit.Git(t, tree, "commit", "-q", "-m", file)
		return testkit.Git(t, tree, "rev-parse", "HEAD")
	}
	claimed := commit("app.go")
	tip := commit("docs/a.md")
	testkit.Git(t, tree, "checkout", "-q", "-b", "base-side", base)
	commit("other.go")
	testkit.Git(t, tree, "checkout", "-q", "-")
	testkit.Git(t, tree, "merge", "-q", "--no-ff", "-m", "merge base", "base-side")
	mergedHead := testkit.Git(t, tree, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(dir, "preship"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ madeOn, head string }{
		"made on claimed, merge + docs": {claimed, mergedHead},
		"made on tip, then merge":       {tip, mergedHead},
		"made on tip, tip dropped":      {tip, claimed},
	} {
		t.Run(name, func(t *testing.T) {
			testkit.Write(t, filepath.Join(dir, "preship", "smoke.json"), testkit.JsonLine(t, PreshipRecord{
				Check: "smoke", Result: "pass", Head: claimed, MadeOn: tc.madeOn, Started: tc.madeOn,
			}))
			whys, notes := LeadCheckRefusals(dir, tree, claimed, tc.head, false, []string{"docs/**"})
			if len(whys) != 0 {
				t.Fatalf("unexpected refusals: %q", whys)
			}
			if len(notes) != 1 || !strings.Contains(notes[0], "made on "+tc.madeOn[:7]+", not on the head "+tc.head[:7]) {
				t.Fatalf("unexpected notes: %q", notes)
			}
		})
	}
}

// The line for a lead check offers the executor's own run (t:#354), on the claimed head: not for smoke and
// docs, not on a regenerated merge, where horde gate --record refuses that head, and not after any fail the lead recorded,
// on whatever head: that run may be older than the fail.
func TestAwaitingOffersTheExecutorsRun(t *testing.T) {
	_, tree := testkit.Repo(t)
	commit := func(msg string) string {
		testkit.Git(t, tree, "commit", "-q", "--allow-empty", "-m", msg)
		return testkit.Git(t, tree, "rev-parse", "HEAD")
	}
	old, claimed, tip, next := commit("old"), commit("claimed"), commit("tip"), commit("next")
	const only = "run it (--started is true only for a run begun after this line on that head: repeat an earlier or a refused run), then "
	offered := "run it (--started is true only for a run begun after this line on that head, or for the executor's own run of the check's exact command on " + claimed[:7] + ": record that one with --started " +
		claimed[:7] + " and name it in the notes as the executor's own word; repeat any other earlier or a refused run), then "
	for name, c := range map[string]struct {
		check, head, regenTo, failOn, want string
	}{
		"other check":            {"lint", claimed, "", "", offered},
		"on a post-accept tip":   {"lint", next, "", "", offered},
		"on a regen merge":       {"lint", next, next, "", only},
		"smoke":                  {"smoke", claimed, "", "", only},
		"docs":                   {"docs", claimed, "", "", only},
		"fail on the claim":      {"lint", next, "", claimed, only},
		"fail on an earlier tip": {"lint", next, "", tip, only},
		"fail before the claim":  {"lint", claimed, "", old, only},
	} {
		g := &gateRun{dir: t.TempDir(), tree: tree, head: c.head, claimed: claimed, regenTo: c.regenTo}
		rec := PreshipRecord{}
		if c.failOn != "" {
			rec = PreshipRecord{Result: "fail", Head: c.failOn}
		}
		if got := g.awaiting(c.check, rec); !strings.Contains(got, c.want+"horde gate --record "+c.check+" ") || !strings.HasSuffix(got, " --started "+c.head[:7]) {
			t.Errorf("%s: %s", name, got)
		}
	}
}
