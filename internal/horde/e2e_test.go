package horde

// End-to-end test of the delegation cycle. It drives the BUILT binary through its command line and stdin only,
// with hook events taken from testdata/events (shaped on the captures of the live run), never through Go functions
// of the package. The helpers git, repo, write and read are plain test utilities from the other test files.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testRoot holds what TestMain and the helpers build once per run.
var testRoot string

var (
	e2eOnce sync.Once
	e2eDir  string
	e2eBin  string
	e2eErr  string
)

func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "horde-test-")
	if err != nil {
		panic(err)
	}
	home := filepath.Join(root, "home") // no test may write the real data dir
	if err := os.Mkdir(home, 0o700); err != nil {
		panic(err)
	}
	os.Setenv("HORDE_HOME", home)
	testRoot = filepath.Join(root, "shared") // what is built once per run, outside the data dir tests read
	hermeticGit(testRoot)
	repoTemplate = buildRepo()
	code := m.Run()
	os.RemoveAll(root)
	if e2eDir != "" {
		os.RemoveAll(e2eDir)
	}
	os.Exit(code)
}

// binary builds horde once per test run.
func binary(t *testing.T) string {
	t.Helper()
	e2eOnce.Do(func() {
		dir, err := os.MkdirTemp("", "horde-e2e-")
		if err != nil {
			e2eErr = err.Error()
			return
		}
		e2eDir, e2eBin = dir, filepath.Join(dir, "horde")
		if out, err := exec.Command("go", "build", "-o", e2eBin, "../../cmd/horde").CombinedOutput(); err != nil {
			e2eErr = "go build: " + err.Error() + "\n" + string(out)
		}
	})
	if e2eErr != "" {
		t.Fatal(e2eErr)
	}
	return e2eBin
}

type result struct {
	code        int
	out, errOut string
}

// run2 executes the binary. HORDE_WORKER would silence every hook, so it is removed from the environment.
func run2(t *testing.T, stdinText string, args ...string) result {
	t.Helper()
	cmd := exec.Command(binary(t), args...)
	cmd.Stdin = strings.NewReader(stdinText)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HORDE_WORKER=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	r := result{}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		r.code = ee.ExitCode()
	}
	r.out, r.errOut = o.String(), e.String()
	return r
}

// fixture loads testdata/events/<name>.json and replaces each "{{KEY}}" string value with the JSON of vals[KEY].
func fixture(t *testing.T, name string, vals map[string]string) string {
	t.Helper()
	text := read(t, filepath.Join("testdata", "events", name+".json"))
	for k, v := range vals {
		b, _ := json.Marshal(v)
		text = strings.ReplaceAll(text, `"{{`+k+`}}"`, string(b))
	}
	if strings.Contains(text, "{{") {
		t.Fatalf("fixture %s has an unfilled placeholder:\n%s", name, text)
	}
	return text
}

// touchAfter sets the file's modification time to a millisecond after ref. The tests order events by explicit file
// times, never by sleeping; on equal ledger times the later line wins.
func touchAfter(t *testing.T, path string, ref time.Time) {
	t.Helper()
	m := ref.Add(time.Millisecond)
	if err := os.Chtimes(path, m, m); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || !fi.ModTime().After(ref) {
		t.Fatalf("the file system keeps modification times too coarsely for this test: %v", err)
	}
}

func parseTime(t *testing.T, v any) time.Time {
	t.Helper()
	s, _ := v.(string)
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("not a time: %v", v)
	}
	return at
}

// cycle is one executor's world: a main checkout with .horde/, the tree it works in, its session and its task.
type cycle struct {
	t                      *testing.T
	main, tree             string // tree is the worktree, or the main checkout itself
	session, id            string
	taskDir                string
	transcript             string // the session transcript path sent in events
	agent, agentTranscript string // set for a named subagent: its id and transcript
}

func (c *cycle) report() string { return filepath.Join(c.taskDir, "report.json") }

// setup runs horde init in the main checkout and writes a brief made from the installed template.
func (c *cycle) setup() {
	t := c.t
	r := run2(t, "", "init", c.main)
	if r.code != 0 || !strings.Contains(r.out, "created "+filepath.Join(c.main, ".horde", "HORDE.md")) || !strings.Contains(r.out, "brief-template.md") {
		t.Fatalf("init: %d %q %q", r.code, r.out, r.errOut)
	}
	for _, f := range []string{"HORDE.md", "brief-template.md", "profile.md", "tasks"} {
		if _, err := os.Stat(filepath.Join(c.main, ".horde", f)); err != nil {
			t.Fatalf("init left no %s: %v", f, err)
		}
	}
	if !strings.Contains(read(t, filepath.Join(c.main, ".git", "info", "exclude")), ".horde/") {
		t.Error("init did not exclude .horde/")
	}
	c.taskDir = filepath.Join(c.main, ".horde", "tasks", c.id)
	if err := os.MkdirAll(c.taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.taskDir, "brief.md"), fillBrief(read(t, filepath.Join(c.main, ".horde", "brief-template.md")), c.id, git(t, c.main, "rev-parse", "--short", "HEAD")))
}

const checkCmd = "go test ./..."

// fillBrief replaces the template's placeholders: one command check, one Behaviour bullet.
func fillBrief(tmpl, id, sha string) string {
	repl := map[string]string{
		"# Task":            "# Task " + id + ": e2e cycle",
		"Ticket:":           "Ticket: none     Lead session: lead     Base: main @ " + sha,
		"Mode:":             "Mode: session",
		"Methodology:":      "Methodology: dev",
		"Model:":            "Model: sonnet          Effort: medium",
		"Isolation:":        "Isolation: lead's tree",
		"Setup:":            "Setup: none",
		"Commit:":           "Commit: none (lead commits)",
		"Budget:":           "Budget: none",
		"- `<a check":       "- `" + checkCmd + "` passes",
		"- `<the profile's": "\x00",
		"- Behaviour:":      "- Behaviour: the thing works",
		"- Smoke:":          "- Smoke: none",
		"Model-justif":      "\x00",
		"<What must be":     "The cycle works.",
	}
	var out []string
	for _, line := range strings.Split(tmpl, "\n") {
		for prefix, to := range repl {
			if strings.HasPrefix(line, prefix) {
				line = to
				break
			}
		}
		if line != "\x00" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func TestFillBriefReplacesSetup(t *testing.T) {
	tmpl := "Isolation: lead's tree\nSetup: <command or skill from .horde/profile.md Setup, or none>"
	want := "Isolation: lead's tree\nSetup: none"
	if got := fillBrief(tmpl, "ONBOARD-TEST", "abc123"); got != want {
		t.Fatalf("fillBrief left Setup unfilled:\n%s", got)
	}
}

// newReport runs horde report new and fills the skeleton the way an executor would.
func (c *cycle) newReport(status string) {
	t := c.t
	r := run2(t, "", "report", "new", c.taskDir)
	if r.code != 0 || !strings.Contains(r.out, "created "+c.report()) {
		t.Fatalf("report new: %+v", r)
	}
	var rep map[string]any
	if err := json.Unmarshal([]byte(read(t, c.report())), &rep); err != nil {
		t.Fatal(err)
	}
	rep["status"], rep["summary"] = status, "all checks run"
	for _, s := range rep["stages"].([]any) {
		m := s.(map[string]any)
		m["status"], m["evidence"] = "done", "done"
	}
	dw := rep["done_when"].([]any)
	if len(dw) != 2 || dw[0].(map[string]any)["kind"] != "command" || dw[0].(map[string]any)["check"] != checkCmd || dw[1].(map[string]any)["kind"] != "behaviour" {
		t.Fatalf("the skeleton does not mirror the brief: %v", dw)
	}
	for _, d := range dw {
		m := d.(map[string]any)
		m["result"], m["evidence"] = "pass", "observed"
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	write(t, c.report(), string(b))
	if r := run2(t, "", "report", "check", c.taskDir, "--no-ledger"); r.code != 0 || strings.TrimSpace(r.out) != "ok" {
		t.Fatalf("the filled report is not valid: %+v", r)
	}
}

func (c *cycle) vals(extra map[string]string) map[string]string {
	v := map[string]string{"SESSION": c.session, "TRANSCRIPT": c.transcript, "CWD": c.tree, "SCRATCH": filepath.Join(c.main, "scratch"),
		"AGENT": c.agent, "AGENT_TRANSCRIPT": c.agentTranscript}
	for k, x := range extra {
		v[k] = x
	}
	return v
}

// ran feeds a command result to hook post-tool. kind is failure, failed or success.
func (c *cycle) ran(kind, toolUseID string) {
	c.t.Helper()
	name := map[string]string{"failure": "post-tool-PostToolUseFailure", "failed": "post-tool-PostToolUse-failed", "success": "post-tool-PostToolUse-success"}[kind]
	if c.agent != "" {
		name += "-subagent"
	}
	r := run2(c.t, fixture(c.t, name, c.vals(map[string]string{"COMMAND": checkCmd, "TOOL_USE_ID": toolUseID})), "hook", "post-tool")
	if r.code != 0 || r.out != "" || r.errOut != "" {
		c.t.Fatalf("post-tool %s: hooks stay silent: %+v", kind, r)
	}
}

// failingRun is the real pair for a failed command: the failure event, then a PostToolUse with a string response.
func (c *cycle) failingRun(toolUseID string) {
	c.ran("failure", toolUseID)
	c.ran("failed", toolUseID)
}

func (c *cycle) ledger() []map[string]any {
	c.t.Helper()
	return readLedger(c.t, filepath.Join(c.main, ".horde", "ledger", c.session+".jsonl"))
}

// stop sends the stop event with the given last message.
func (c *cycle) stop(last string) result {
	c.t.Helper()
	name := "stop-Stop"
	if c.agent != "" {
		name = "stop-SubagentStop"
	}
	return run2(c.t, fixture(c.t, name, c.vals(map[string]string{"MESSAGE": last})), "hook", "stop")
}

func (c *cycle) claim() string { return "Done.\n\nReport: " + c.report() }

func (c *cycle) silent(last string) {
	c.t.Helper()
	if r := c.stop(last); r.code != 0 || r.out != "" || r.errOut != "" {
		c.t.Fatalf("want a silent stop, got %+v", r)
	}
}

// blocked asserts a block decision and returns its reason.
func (c *cycle) blocked(last string) string {
	c.t.Helper()
	r := c.stop(last)
	var d struct{ Decision, Reason string }
	if r.code != 0 || json.Unmarshal([]byte(r.out), &d) != nil || d.Decision != "block" {
		c.t.Fatalf("want a block decision, got %+v", r)
	}
	return d.Reason
}

func (c *cycle) stopCheck() map[string]any {
	c.t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(read(c.t, filepath.Join(c.taskDir, "stop-check.json"))), &m); err != nil {
		c.t.Fatal(err)
	}
	return m
}

func (c *cycle) noStopCheck() {
	c.t.Helper()
	if _, err := os.Stat(filepath.Join(c.taskDir, "stop-check.json")); err == nil {
		c.t.Fatal("stop-check.json must not exist")
	}
}

func (c *cycle) accept() result {
	c.t.Helper()
	return run2(c.t, "", "report", "check", c.taskDir, "--accept")
}

func mustContain(t *testing.T, what, text string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(text, s) {
			t.Errorf("%s: want %q in:\n%s", what, s, text)
		}
	}
}

// transcriptFile writes a session transcript whose first user message has the given content.
func transcriptFile(t *testing.T, name string, content any) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	write(t, p, jsonl(userLine(content), map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "on it"}}}}))
	return p
}

// childSession is an agent-deck child: its own worktree, the launch message wrapped in the agent-deck envelope.
func childSession(t *testing.T, id string) *cycle {
	t.Helper()
	mainDir, wt := repo(t)
	c := &cycle{t: t, main: mainDir, tree: wt, session: "session-" + id, id: id}
	c.setup()
	c.transcript = transcriptFile(t, "child.jsonl", "[agent-deck from:lead-1]\nTask "+id+": implement. Brief: "+filepath.Join(c.taskDir, "brief.md"))
	return c
}

// Scenario A: the whole cycle of a child session in its own worktree.
func TestE2EChildSessionInOwnWorktree(t *testing.T) {
	c := childSession(t, "T-1")
	edited := filepath.Join(c.tree, "a.txt")

	// 2. a question is not a claim of completion
	c.silent("Which of the two layouts do you want?")
	c.noStopCheck()

	// 3. a claim with no report is refused with the specific problem
	reason := c.blocked(c.claim())
	mustContain(t, "no report", reason, "- report.json: not found at "+c.report(), "horde report new")
	c.noStopCheck()

	// 4. the check fails (the real pair), the report says pass: refused
	c.newReport("success")
	c.failingRun("toolu_fail1")
	for _, e := range c.ledger() {
		if e["ok"] != false || e["cmd"] != checkCmd || e["id"] != "toolu_fail1" {
			t.Errorf("both events of a failed command are recorded as failures: %v", e)
		}
	}
	reason = c.blocked(c.claim())
	mustContain(t, "failed check", reason, checkCmd, "ran only and failed")
	c.noStopCheck()

	// 5. the check passes, but a tracked file changes before the claim: refused naming the file
	c.ran("success", "toolu_ok1")
	l := c.ledger()
	write(t, edited, "edited before the claim\n")
	touchAfter(t, edited, parseTime(t, l[len(l)-1]["ts"]))
	reason = c.blocked(c.claim())
	mustContain(t, "stale check", reason, "a.txt", "run the check again after your last change")
	c.noStopCheck()

	// 5b. the check runs again after the change: accepted
	c.ran("success", "toolu_ok2")
	c.silent(c.claim())
	sc := c.stopCheck()
	if sc["ok"] != true || sc["gave_up"] != nil || sc["key"] != c.session || sc["tree"] != c.tree || sc["report_sha256"] == "" {
		t.Errorf("stop-check.json: %v", sc)
	}
	if r := c.accept(); r.code != 0 || strings.TrimSpace(r.out) != "ok, status: success" {
		t.Fatalf("accept: %+v", r)
	}

	// 6. a tracked file changes after the stop check: not accepted until a new run and a new claim
	checked := parseTime(t, sc["checked_at"])
	write(t, edited, "edited after the check\n")
	touchAfter(t, edited, checked)
	r := c.accept()
	if r.code != 1 {
		t.Fatalf("accept after a change: %+v", r)
	}
	mustContain(t, "accept after a change", r.out, "a.txt", "claim completion again")
	c.ran("success", "toolu_ok3")
	c.silent(c.claim())
	if c.stopCheck()["checked_at"] == sc["checked_at"] {
		t.Error("the new claim records a new stop check")
	}
	if r := c.accept(); r.code != 0 || strings.TrimSpace(r.out) != "ok, status: success" {
		t.Fatalf("accept after the second check: %+v", r)
	}

	// 7. the executor stops with a blocked report: the hook lets it stop, the lead does not accept it as done
	var rep map[string]any
	if err := json.Unmarshal([]byte(read(t, c.report())), &rep); err != nil {
		t.Fatal(err)
	}
	rep["status"], rep["summary"] = "blocked", "cannot go on: the schema is missing"
	b, _ := json.MarshalIndent(rep, "", "  ")
	write(t, c.report(), string(b))
	c.silent(c.claim())
	if r := run2(t, "", "report", "check", c.taskDir, "--no-ledger"); r.code != 0 {
		t.Errorf("a blocked report is valid: %+v", r)
	}
	r = c.accept()
	if r.code != 1 || strings.TrimSpace(r.out) != "not accepted: the executor reports status blocked\ncannot go on: the schema is missing" {
		t.Errorf("accept of a blocked report: %+v", r)
	}
}

// Scenario B: a named subagent in the lead's tree; its tool events carry the lead's session id and its own agent_id.
func TestE2ETeammateSubagentInLeadsTree(t *testing.T) {
	mainDir, _ := repo(t)
	c := &cycle{t: t, main: mainDir, tree: mainDir, session: "lead-session", id: "T-2", agent: "agentexec1"}
	c.setup()
	brief := filepath.Join(c.taskDir, "brief.md")
	c.transcript = transcriptFile(t, "lead.jsonl", "do the work")
	wrap := func(summary, text string) []any {
		return []any{map[string]any{"type": "text", "text": `<teammate-message teammate_id="team-lead" summary="` + summary + `">` + "\n" + text + "\n</teammate-message>"}}
	}

	// a reviewer-style prompt that only mentions the brief path is not an executor: never checked
	reviewer := *c
	reviewer.agent, reviewer.agentTranscript = "agentrev1", transcriptFile(t, "reviewer.jsonl", wrap("Review T-2", "Review the package for task T-2. The brief is at "+brief+". Report: "+c.report()))
	reviewer.silent(c.claim())
	c.noStopCheck()
	if _, err := os.Stat(filepath.Join(c.main, ".horde", "sessions", "agentrev1")); err == nil {
		t.Error("a reviewer is not remembered as an executor")
	}

	// the executor: detected through the teammate wrapper
	c.agentTranscript = transcriptFile(t, "executor.jsonl", wrap("Implement T-2", "Task T-2: implement. Brief: "+brief))
	c.newReport("success")
	c.failingRun("toolu_bfail1")
	if l := c.ledger(); len(l) != 1 || l[0]["agent"] != "agentexec1" || l[0]["ok"] != false {
		t.Errorf("the subagent's events land in the lead's session ledger: %v", l)
	}
	mustContain(t, "failed check", c.blocked(c.claim()), checkCmd, "failed")

	// a success-shaped event and a failure event with one id never come from one call, and the writer keeps
	// only the first of them; the reader's rule for such rows is tested in TestFailedLineCancelsPassingLinesWithTheSameID.

	c.ran("success", "toolu_bok1")
	c.silent(c.claim())
	sc := c.stopCheck()
	if sc["ok"] != true || sc["key"] != "agentexec1" || sc["session"] != "lead-session" {
		t.Errorf("stop-check.json: %v", sc)
	}
	if r := c.accept(); r.code != 0 || strings.TrimSpace(r.out) != "ok, status: success" {
		t.Fatalf("accept: %+v", r)
	}
}

// Scenario C: the same refusal three times, then the hook gives up and the lead is told.
func TestE2ELoopGuard(t *testing.T) {
	c := childSession(t, "T-3")
	problem := "- report.json: not found at " + c.report()
	first := c.blocked(c.claim())
	mustContain(t, "refusal", first, problem, "horde report new")
	for i := 0; i < 2; i++ {
		if again := c.blocked(c.claim()); again != first {
			t.Errorf("refusal %d differs from the first:\n%s\n---\n%s", i+2, again, first)
		}
	}
	c.silent(c.claim())
	sc := c.stopCheck()
	if sc["gave_up"] != true || sc["ok"] != false || !strings.Contains(strings.Join(anyStrings(sc["problems"]), "\n"), "report.json: not found at "+c.report()) {
		t.Errorf("stop-check.json after giving up: %v", sc)
	}
	r := c.accept()
	if r.code != 1 {
		t.Fatalf("accept: %+v", r)
	}
	mustContain(t, "accept after giving up", r.out, "gave up")
}

func anyStrings(v any) []string {
	var out []string
	arr, _ := v.([]any)
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
