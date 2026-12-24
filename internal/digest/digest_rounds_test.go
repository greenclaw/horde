package digest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/gate"
)

func roundsTask(t *testing.T, dir string, files map[string]string, times map[string]time.Time) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, at := range times {
		if err := os.Chtimes(filepath.Join(dir, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDigestRoundsTable(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal", "work")
	tasks := filepath.Join(e.repo("personal"), ".horde", "tasks")
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	brief := func(model, method string) string {
		return "# T\nRun config\nMethodology: " + method + "  more\nModel: " + model + "   Effort: medium\n"
	}
	rep := func(n int) string {
		return `{"changed_files":[` + strings.TrimSuffix(strings.Repeat(`"f",`, n), ",") + `]}`
	}
	// A-1, A-2: sonnet dev 0-2 files; A-1 has 3 rounds, 3 labels; times 30 and 60 min -> median 45
	roundsTask(t, filepath.Join(tasks, "A-1"), map[string]string{"brief.md": brief("sonnet", "dev"), "launch.txt": "x", "report.json": rep(2), "ship.json": "{}",
		"fix-round-1.md": "[brief] a\n  [fix] b\n[execution] c\nplain\n", "fix-round-2.md": "[fix] d\n", "fix-round-3.md": "[fix] e\n"},
		map[string]time.Time{"launch.txt": t0, "ship.json": t0.Add(30 * time.Minute)})
	roundsTask(t, filepath.Join(tasks, "A-2"), map[string]string{"brief.md": brief("sonnet", "dev"), "launch.txt": "x", "report.json": rep(1)},
		map[string]time.Time{"launch.txt": t0, "report.json": t0.Add(60 * time.Minute)})
	// escalated, 7 files, ultra-dev, negative span -> no time
	roundsTask(t, filepath.Join(tasks, "A-3"), map[string]string{"brief.md": brief("sonnet", "ultra-dev"), "report.json": rep(7),
		"sends.jsonl": "{\"kind\":\"model\",\"model\":\"opus\",\"result\":\"switched\"}\n"},
		map[string]time.Time{"brief.md": t0.Add(time.Hour), "report.json": t0})
	// unreadable report fields: unknown size, unknown methodology; no report: ignored; corrupt report: unknown size
	roundsTask(t, filepath.Join(tasks, "A-4"), map[string]string{"brief.md": "Model: opus\nMethodology: weird\n", "report.json": "not json"}, nil)
	roundsTask(t, filepath.Join(tasks, "A-5"), map[string]string{"brief.md": brief("sonnet", "dev")}, nil)
	roundsTask(t, filepath.Join(e.repo("work"), ".horde", "tasks", "W-1"), map[string]string{"brief.md": brief("sonnet", "dev"), "report.json": rep(4)}, nil)

	d := &digest{Side: "personal"}
	d.readRounds([]string{e.repo("personal")})
	got := map[string]roundsRow{}
	for _, r := range d.Rounds {
		got[r.Model+"|"+r.Size+"|"+r.Methodology] = r
	}
	if len(got) != 3 {
		t.Fatalf("rows: %+v", d.Rounds)
	}
	a := got["sonnet|0-2|dev"]
	if a.Tasks != 2 || a.MeanRounds != 1.5 || a.Rounds3 != 1 || a.Brief != 1 || a.Fix != 3 || a.Execution != 1 || a.MedianMinutes == nil || *a.MedianMinutes != 45 || a.NoTime != 0 {
		t.Errorf("sonnet 0-2 dev: %+v", a)
	}
	if b := got["sonnet->opus|>=7|ultra-dev"]; b.Tasks != 1 || b.MedianMinutes != nil || b.NoTime != 1 {
		t.Errorf("escalated: %+v", b)
	}
	if c := got["opus|unknown|unknown"]; c.Tasks != 1 {
		t.Errorf("unknown: %+v", c)
	}
	if text := d.roundsText(); !strings.Contains(text, "sonnet | 0-2 | dev | 2 | 1.50 | 1 | 1 | 3 | 1 | 0 | 0 | 45 | 0") {
		t.Errorf("text:\n%s", text)
	}
}

func TestDigestRoundsOneArrowPerSwitchedRow(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	roundsTask(t, filepath.Join(e.repo("personal"), ".horde", "tasks", "M-1"), map[string]string{"brief.md": "Methodology: dev\nModel: sonnet\n", "report.json": "{}",
		"sends.jsonl": "{\"kind\":\"model\",\"model\":\"opus\",\"result\":\"switched\"}\n{\"kind\":\"model\",\"model\":\"sonnet\",\"result\":\"refused: busy\"}\n{\"kind\":\"model\",\"model\":\"sonnet\",\"result\":\"switched; set failed: x\"}\n"}, nil)
	d := &digest{Side: "personal"}
	d.readRounds([]string{e.repo("personal")})
	if len(d.Rounds) != 1 || d.Rounds[0].Model != "sonnet->opus->sonnet" {
		t.Errorf("rows: %+v", d.Rounds)
	}
}

// A real fix-round file (LOOP-2 round 1): labels are markdown bullets. A "switched; set failed" send still counts.
func TestDigestRoundsRealFixRound(t *testing.T) {
	e := newDigestEnv(t)
	real, err := os.ReadFile("testdata/fix-round-bullets.md")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.repo("personal"), ".horde", "tasks", "R-1")
	roundsTask(t, dir, map[string]string{"brief.md": "Methodology: dev\nModel: sonnet\n", "report.json": `{"changed_files":["a"]}`, "fix-round-1.md": string(real),
		"fix-round-2.md": "1. [fix] numbered\n* [brief] star\n    - [execution] indented\n[fixme] no\n- [review] F1 | minor | a.go | gate round\n  its continuation\n", "sends.jsonl": "{\"kind\":\"model\",\"result\":\"switched; set failed: x\"}\n",
		// a round horde gate wrote: continuation lines quote reviewers, only its own [review] lines count
		"fix-round-3.md": fmt.Sprintf(gate.FixRoundHeader, 3, "abcdef1234") + "\n## reviewer\n- [smoke] a reviewer's lead-in\n- [review] F1 | minor | a | x\n  [fix] quoted\n- [review] F2 | minor | b | y\n    - [execution] quoted\n",
		// a lead-check round: the lead's notes are continuation lines, only the gate's own label lines count
		"fix-round-4.md": fmt.Sprintf(gate.LeadCheckRoundHeader, 4, "abcdef1234") + "\n- [smoke] 500 on /a\n  - [fix] quoted\n- [check] lint-ui: x\n- [docs] stale\n"}, nil)
	d := &digest{}
	d.readRounds([]string{e.repo("personal")})
	if len(d.Rounds) != 1 || d.Rounds[0].Model != "sonnet->opus" || d.Rounds[0].Brief != 2+1 || d.Rounds[0].Execution != 2+1 || d.Rounds[0].Fix != 1 || d.Rounds[0].Review != 1+2 || d.Rounds[0].LeadCheck != 3 {
		t.Errorf("%+v", d.Rounds)
	}
}

func TestDigestRoundsNotes(t *testing.T) {
	e := newDigestEnv(t)
	tasks := filepath.Join(e.repo("personal"), ".horde", "tasks")
	// bad sends row: noted, valid switched row after it still counts
	roundsTask(t, filepath.Join(tasks, "N-1"), map[string]string{"brief.md": "Model: sonnet\n", "report.json": "{}", "sends.jsonl": "oops\n{\"kind\":\"model\",\"result\":\"switched\"}\n"}, nil)
	// a label line past 1 MiB: still counted (no scanner limit)
	roundsTask(t, filepath.Join(tasks, "N-2"), map[string]string{"brief.md": "Model: haiku\n", "report.json": "{}", "fix-round-1.md": "[fix] " + strings.Repeat("x", 2<<20) + "\n- [brief] after\n"}, nil)
	// fix-round file that cannot be read, and an unreadable task dir
	roundsTask(t, filepath.Join(tasks, "N-3"), map[string]string{"brief.md": "Model: opus\n", "report.json": "{}", "fix-round-1.md": "[fix] a\n"}, nil)
	if err := os.Chmod(filepath.Join(tasks, "N-3", "fix-round-1.md"), 0); err != nil {
		t.Fatal(err)
	}
	roundsTask(t, filepath.Join(tasks, "N-4"), map[string]string{"report.json": "{}"}, nil)
	d := &digest{}
	d.readRounds([]string{e.repo("personal")})
	notes := strings.Join(d.Notes, "\n")
	if !strings.Contains(notes, "N-1/sends.jsonl") {
		t.Errorf("bad sends row not noted: %s", notes)
	}
	if !strings.Contains(notes, "N-3/fix-round-1.md") {
		t.Errorf("unreadable fix round not noted: %s", notes)
	}
	var sawEscalated, sawLong bool
	for _, r := range d.Rounds {
		sawEscalated = sawEscalated || (r.Model == "sonnet->opus" && r.Tasks == 1)
		sawLong = sawLong || (r.Model == "haiku" && r.Fix == 1 && r.Brief == 1)
	}
	if !sawEscalated || !sawLong {
		t.Errorf("%+v", d.Rounds)
	}
}

func TestDigestRoundsDirError(t *testing.T) {
	e := newDigestEnv(t)
	dir := filepath.Join(e.repo("personal"), ".horde", "tasks", "D-1")
	roundsTask(t, dir, map[string]string{"report.json": "{}", "fix-round-1.md": "[fix] a\n"}, nil)
	if err := os.Chmod(dir, 0o300); err != nil { // searchable but not listable
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	d := &digest{}
	d.addRoundsTask(map[[3]string]*roundsAcc{}, dir)
	if !strings.Contains(strings.Join(d.unread, "\n"), "cannot read the fix rounds of") { // the mark must not move
		t.Errorf("unread: %v", d.unread)
	}
}

func TestDigestRoundsInOutput(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal", "work")
	roundsTask(t, filepath.Join(e.repo("personal"), ".horde", "tasks", "A-1"), map[string]string{"brief.md": "Model: sonnet\nMethodology: dev\n", "report.json": `{"changed_files":["a"]}`}, nil)
	roundsTask(t, filepath.Join(e.repo("work"), ".horde", "tasks", "W-1"), map[string]string{"brief.md": "Model: haiku\n", "report.json": "{}"}, nil)
	var out, errb strings.Builder
	if code := RunDigest([]string{"--side", "personal", "--all", "--json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), `"rounds"`) || !strings.Contains(out.String(), "sonnet") || strings.Contains(out.String(), "haiku") {
		t.Errorf("json: %s", out.String())
	}
	out.Reset()
	if code := RunDigest([]string{"--side", "personal", "--all"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "## Fix rounds by executor model") {
		t.Errorf("text (exit %d): %s", code, out.String())
	}
}

// The texts of the [brief] findings of the window: dated by the first row of sends.jsonl, else by the file time.
func TestDigestBriefFindings(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal", "work")
	in, before := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC), time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	tasks := filepath.Join(e.repo("personal"), ".horde", "tasks")
	send := func(file string, at time.Time) string {
		return fmt.Sprintf("{\"kind\":\"message\",\"file\":\"/x/%s\",\"at\":%q,\"result\":\"landed\"}\n", file, at.Format(time.RFC3339))
	}
	secret := "ghp_" + strings.Repeat("a", 36)
	roundsTask(t, filepath.Join(tasks, "B-1"), map[string]string{"report.json": "{}",
		// round 1: sent in the window, touched later; round 2: sent before it, touched inside; round 3: no row, file time
		"sends.jsonl":    send("fix-round-1.md", in) + send("fix-round-1.md", in.AddDate(0, 6, 0)) + send("fix-round-2.md", before) + "{\"file\":\"fix-round-3.md\",\"at\":\"\"}\n",
		"fix-round-1.md": "- [brief] Write scope lacks a.go\n  its continuation\n- [fix] not shown\n- [brief] " + strings.Repeat("y", 190) + " " + secret + "\n",
		"fix-round-2.md": "- [brief] sent before\n",
		"fix-round-3.md": "1. [brief] by file time\n[brief] see ~/work/acme/x.go\n[brief] acme " + strings.Repeat("z", 200) + " ~/work/acme/x.go\n[brief] acme TOKEN=~/work/acme/x\n"},
		map[string]time.Time{"fix-round-1.md": in.AddDate(1, 0, 0), "fix-round-2.md": in, "fix-round-3.md": in})
	roundsTask(t, filepath.Join(tasks, "B-2"), map[string]string{"report.json": "{}", "fix-round-1.md": "[brief] old file\n",
		"fix-round-2.md": fmt.Sprintf(gate.FixRoundHeader, 2, "abcdef1234") + "\n- [review] F1 | x\n  [brief] quoted\n"},
		map[string]time.Time{"fix-round-1.md": before, "fix-round-2.md": in})
	roundsTask(t, filepath.Join(e.repo("work"), ".horde", "tasks", "W-1"), map[string]string{"report.json": "{}", "fix-round-1.md": "[brief] other side\n"},
		map[string]time.Time{"fix-round-1.md": in})

	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if code != 0 || errs != "" {
		t.Fatalf("exit %d: %s", code, errs)
	}
	want := "\n## [brief] findings of fix rounds (6)\n" + filepath.Base(e.repo("personal")) + "\n" +
		"  - B-1: Write scope lacks a.go\n  - B-1: " + strings.Repeat("y", 190) + " …"
	if !strings.Contains(out, want) || !strings.Contains(out, "\n  - B-1: by file time\n"+strings.Repeat("  - B-1: "+hiddenText+"\n", 3)) {
		t.Errorf("want %q in:\n%s", want, out)
	}
	for _, absent := range []string{"ghp_", "acme", "sent before", "old file", "quoted", "other side", "not shown", "continuation"} {
		if strings.Contains(out, absent) {
			t.Errorf("%q printed:\n%s", absent, out)
		}
	}
	if j, _, _ := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil, "--json"); !strings.Contains(j, "Write scope lacks a.go") || strings.Contains(j, "acme") {
		t.Errorf("json: %s", j)
	}
}

// A round of the window that cannot be read holds back the mark, an older one is only noted. A task without a report
// is not in the table, its findings are shown. A finding with nothing behind its label takes the next line.
func TestDigestBriefFindingsNotLost(t *testing.T) {
	e := newDigestEnv(t)
	in := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	tasks := filepath.Join(e.repo("personal"), ".horde", "tasks")
	roundsTask(t, filepath.Join(tasks, "L-1"), map[string]string{"fix-round-1.md": "- [brief]\n\n  on the next line\n- [brief]\n- [fix] other\n[brief] \n- [brief] [fix] in the text\n- [brief]\n- [owner] rename\n"},
		map[string]time.Time{"fix-round-1.md": in})
	roundsTask(t, filepath.Join(tasks, "L-2"), map[string]string{"report.json": "{}", "fix-round-1.md": "[brief] a\n", "fix-round-2.md": "[brief] b\n"},
		map[string]time.Time{"fix-round-1.md": in, "fix-round-2.md": in.AddDate(0, -2, 0)})
	for _, n := range []string{"fix-round-1.md", "fix-round-2.md"} {
		if err := os.Chmod(filepath.Join(tasks, "L-2", n), 0); err != nil {
			t.Fatal(err)
		}
	}
	d := &digest{Since: in.Add(-time.Hour), Until: in.Add(time.Hour)}
	d.readRounds([]string{e.repo("personal")})
	name := filepath.Base(e.repo("personal"))
	if want := []briefFinding{{name, "L-1", "on the next line"}, {name, "L-1", "(no text)"}, {name, "L-1", "(no text)"}, {name, "L-1", "[fix] in the text"}, {name, "L-1", "(no text)"}}; !slices.Equal(d.BriefFindings, want) {
		t.Errorf("findings %+v", d.BriefFindings)
	}
	if len(d.Rounds) != 1 || d.Rounds[0].Tasks != 1 {
		t.Errorf("rounds %+v", d.Rounds)
	}
	if len(d.unread) != 1 || !strings.Contains(d.unread[0], "L-2/fix-round-1.md") || !strings.Contains(strings.Join(d.Notes, "\n"), "L-2/fix-round-2.md") {
		t.Errorf("unread %q, notes %q", d.unread, d.Notes)
	}
}

// capPrompt cuts from the bottom: the findings stand above the lessons.
func TestDigestBriefFindingsBeforeLessons(t *testing.T) {
	d := &digest{BriefFindings: []briefFinding{{"r", "T-1", "a"}, {"r", "T-2", "b"}, {"s", "T-3", "c"}}, Lessons: []lesson{{"r", "T-1", "lessons", "l"}}}
	out := d.text()
	i, j := strings.Index(out, "\n## [brief] findings of fix rounds (3)\nr\n  - T-1: a\n  - T-2: b\ns\n  - T-3: c\n"), strings.Index(out, "\n## Report lessons")
	if i < 0 || j < i {
		t.Errorf("findings at %d, lessons at %d:\n%s", i, j, out)
	}
}
