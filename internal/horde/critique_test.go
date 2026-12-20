package horde

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenclaw/horde/internal/gate"
	"github.com/greenclaw/horde/internal/testkit"
)

// setBriefCritique puts line (a whole brief line, or several) first in the brief's Stage owners section.
func setBriefCritique(t *testing.T, taskDir, line string) {
	t.Helper()
	p := filepath.Join(taskDir, "brief.md")
	b, _ := os.ReadFile(p)
	s := string(b)
	if !strings.Contains(s, "## Stage owners\n") {
		s += "\n## Stage owners\n"
	}
	testkit.Write(t, p, strings.Replace(s, "## Stage owners\n", "## Stage owners\n"+line+"\n", 1))
}

func pgateFixture(t *testing.T, verdict, status string) string {
	t.Helper()
	dir := t.TempDir()
	testkit.Write(t, filepath.Join(dir, "result.json"), `{"verdict": "`+verdict+`", "objections": []}`)
	testkit.Write(t, filepath.Join(dir, "stats.json"), `{"conversation_id": "conv-123", "status": "`+status+`", "verdict": "`+verdict+`"}`)
	return filepath.Join(dir, "result.json")
}

func fakeWorkflow(t *testing.T, name, status, result string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	dir := filepath.Join(home, "projects", "p", "sess", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Write(t, filepath.Join(dir, "wf_abc-123.json"),
		`{"workflowName": "`+name+`", "status": "`+status+`", "result": `+result+`}`)
}

func TestCritiqueRecordsPgateAndShipAccepts(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	res := pgateFixture(t, "revise", "SUCCESS")
	code, out := horde(t, "critique", taskDir, res)
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	rec := readShip(t, filepath.Join(taskDir, "plan-critique.json"))
	if rec["kind"] != "pgate-agy" || rec["run"] != "conv-123" || rec["verdict"] != "revise" || rec["proven"] != true || rec["sha256"] == "" {
		t.Errorf("%v", rec)
	}
	setBriefCritique(t, taskDir, "Plan critique: lead-done (plan-review-gate on Antigravity, pgate-agy run conv-123)")
	if code, out := horde(t, "ship", taskDir, "7"); code != 0 {
		t.Errorf("%d %s", code, out)
	}
}

func TestCritiqueRefusesUnprovenAndWritesNothing(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	bad := t.TempDir()
	testkit.Write(t, filepath.Join(bad, "result.json"), "{not json")
	testkit.Write(t, filepath.Join(bad, "stats.json"), `{"conversation_id": "c", "status": "SUCCESS"}`)
	cases := map[string]string{
		"unparseable":  filepath.Join(bad, "result.json"),
		"incomplete":   pgateFixture(t, "incomplete", "SUCCESS"),
		"stats failed": pgateFixture(t, "revise", "FAILED"),
	}
	for name, res := range cases {
		if code, out := horde(t, "critique", taskDir, res); code != 1 || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: %d %q", name, code, out)
		}
		if _, err := os.Stat(filepath.Join(taskDir, "plan-critique.json")); err == nil {
			t.Errorf("%s: a record was written", name)
		}
	}
}

func TestCritiqueWorkflowRun(t *testing.T) {
	for _, c := range []struct {
		name, wf, status, result string
		ok                       bool
	}{
		{"ok", "plan-review-gate", "completed", `{"verdict": "proceed"}`, true},
		{"failed", "plan-review-gate", "failed", `{"verdict": "proceed"}`, false},
		{"other workflow", "something", "completed", `{"verdict": "proceed"}`, false},
		{"incomplete", "plan-review-gate", "completed", `{"verdict": "incomplete"}`, false},
		{"no result", "plan-review-gate", "completed", `null`, false},
	} {
		_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
		fakeWorkflow(t, c.wf, c.status, c.result)
		code, out := horde(t, "critique", taskDir, "wf_abc-123")
		if (code == 0) != c.ok {
			t.Errorf("%s: %d %s", c.name, code, out)
		}
		_, err := os.Stat(filepath.Join(taskDir, "plan-critique.json"))
		if (err == nil) != c.ok {
			t.Errorf("%s: record exists=%v", c.name, err == nil)
		}
	}
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	if code, _ := horde(t, "critique", taskDir, "wf_abc-123"); code != 1 {
		t.Errorf("missing run accepted")
	}
}

func TestShipChecksPlanCritiqueRecord(t *testing.T) {
	side := func(mainDir string) string {
		s := filepath.Join(t.TempDir(), "side")
		testkit.Write(t, filepath.Join(mainDir, ".horde", "profile.md"), shipLabel+"touch "+s+"; echo DONE\n")
		return s
	}
	const leadDone = "Plan critique: lead-done (plan-review-gate run conv-123) (do not repeat)"
	good := `{"kind": "pgate-agy", "task": "T1", "run": "conv-123", "verdict": "revise", "proven": true}`
	for _, c := range []struct {
		name, brief, record string
		ok                  bool
	}{
		{"no record", leadDone, "", false},
		{"run not in line", leadDone, `{"run": "other", "verdict": "revise"}`, false},
		{"malformed", leadDone, "{", false},
		{"empty run", leadDone, `{"run": "", "verdict": "revise"}`, false},
		{"incomplete", leadDone, `{"run": "conv-123", "verdict": "incomplete"}`, false},
		{"no verdict", leadDone, `{"run": "conv-123"}`, false},
		{"matching", leadDone, good, true},
		{"label in Context only, real line none", "Plan critique: none\n\n## Context\n- Plan critique: lead-done requires a record", "", true},
		{"table row without colon", "| Plan critique | lead-done (run conv-123) |", "", false},
		{"verdict not proceed or revise", leadDone, `{"kind": "pgate-agy", "task": "T1", "run": "conv-123", "verdict": "Revise", "proven": true}`, false},
		{"wrapped line", "- **Plan critique:** LEAD-DONE (run conv-123)", good, true},
		{"wrapped line, no record", "| plan critique: lead-done (run conv-123)", "", false},
		{"partial run id", leadDone, `{"kind": "pgate-agy", "task": "T1", "run": "conv", "verdict": "revise", "proven": true}`, false},
		{"other task", leadDone, `{"kind": "pgate-agy", "task": "T2", "run": "conv-123", "verdict": "revise", "proven": true}`, false},
		{"not proven", leadDone, `{"kind": "pgate-agy", "task": "T1", "run": "conv-123", "verdict": "revise", "proven": false}`, false},
		{"none", "Plan critique: none", "", true},
	} {
		mainDir, taskDir, _ := shipFixture(t, "")
		s := side(mainDir)
		setBriefCritique(t, taskDir, c.brief)
		if c.record != "" {
			testkit.Write(t, filepath.Join(taskDir, "plan-critique.json"), c.record)
		}
		code, out := horde(t, "ship", taskDir, "7")
		_, ran := os.Stat(s)
		if (code == 0) != c.ok || (ran == nil) != c.ok {
			t.Errorf("%s: %d %s (ran=%v)", c.name, code, out, ran == nil)
		}
		if !c.ok && !strings.Contains(out, "horde critique") {
			t.Errorf("%s: no hint: %s", c.name, out)
		}
	}
}

func TestCritiqueArgsAndStatsChoice(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	res := pgateFixture(t, "revise", "SUCCESS")
	if code, _ := horde(t, "critique", taskDir, res, "--stats"); code != 64 {
		t.Errorf("dangling --stats: %d", code)
	}
	if code, _ := horde(t, "critique", taskDir, "wf_abc", "--stats", "x"); code != 64 {
		t.Errorf("wf with --stats: %d", code)
	}
	dir := filepath.Dir(res)
	testkit.Write(t, filepath.Join(dir, "result.stats.json"), `{"conversation_id": "own", "status": "SUCCESS"}`)
	if code, out := horde(t, "critique", taskDir, res); code != 0 || !strings.Contains(out, "own") {
		t.Errorf("%d %s", code, out)
	}
}

func TestCritiqueFixRound1(t *testing.T) {
	_, taskDir, _ := shipFixture(t, shipLabel+"echo DONE")
	// stats.json of another result: verdict differs
	dir := t.TempDir()
	testkit.Write(t, filepath.Join(dir, "result.json"), `{"verdict": "proceed"}`)
	testkit.Write(t, filepath.Join(dir, "stats.json"), `{"conversation_id": "x", "status": "SUCCESS", "verdict": "revise"}`)
	if code, out := horde(t, "critique", taskDir, filepath.Join(dir, "result.json")); code != 1 || !strings.Contains(out, "--stats") {
		t.Errorf("%d %s", code, out)
	}
	if code, out := horde(t, "critique", taskDir, "wf_abc!"); code != 1 || !strings.Contains(out, "well-formed") {
		t.Errorf("%d %s", code, out)
	}
	// a glob metacharacter in the config root is literal
	root := filepath.Join(t.TempDir(), "r[x")
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	if code, out := horde(t, "critique", taskDir, "wf_abc-123"); code != 1 || !strings.Contains(out, "no persisted") {
		t.Errorf("%d %s", code, out)
	}
	// an unreadable record is not "missing"
	p := filepath.Join(taskDir, "plan-critique.json")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if why := gate.CritiqueRefusal(taskDir); strings.Contains(why, "missing") {
		t.Errorf("%s", why)
	}
}
