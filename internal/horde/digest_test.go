package horde

// Fixtures are shaped like real transcript rows (key sets taken from Claude Code 2.1.332 transcripts).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"horde/internal/testkit"
)

const (
	winSince = "2026-11-12T00:00:00Z"
	winUntil = "2026-11-26T00:00:00Z"
)

type digestEnv struct{ home, data string }

// newDigestEnv points HOME and the horde data dir at temp directories: no test reads the real ~/.claude.
func newDigestEnv(t *testing.T) digestEnv { return newDigestEnvAt(t, "home") }

func newDigestEnvAt(t *testing.T, homeName string) digestEnv {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := digestEnv{home: filepath.Join(base, homeName), data: filepath.Join(base, "data")}
	for _, d := range []string{e.home, e.data} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", e.home)
	t.Setenv("HORDE_HOME", e.data)
	t.Setenv("XDG_DATA_HOME", "")
	return e
}

// encoded is how Claude Code names the transcript folder of a working directory.
func encoded(path string) string {
	return regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(path, "-")
}

// projectDir is the encoded transcript folder of a side.
func (e digestEnv) projectDir(side string) string {
	return filepath.Join(e.home, ".claude", "projects", encoded(e.repo(side)))
}

func appendFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// transcript appends rows to <side project dir>/<rel>; a message row without a cwd gets the side's directory.
func (e digestEnv) transcript(t *testing.T, side, rel string, rows ...map[string]any) {
	t.Helper()
	for _, r := range rows {
		if _, has := r["cwd"]; !has && r["type"] != "api-request-blob" {
			r["cwd"] = e.repo(side)
		}
		appendFile(t, filepath.Join(e.projectDir(side), rel), jsonLine(t, r))
	}
}

type obj = map[string]any

func resultContent(id string, content any) obj {
	return obj{"role": "user", "content": []any{obj{"type": "tool_result", "content": content, "is_error": true, "tool_use_id": id}}}
}

// notError makes the result of a refusal row look as a script result does: is_error false.
func notError(row map[string]any) map[string]any {
	row["message"].(obj)["content"].([]any)[0].(obj)["is_error"] = false
	return row
}

// refusal is the user row that carries a refused tool call's result.
func refusal(ts, id string, content any) map[string]any {
	return obj{"parentUuid": "p", "isSidechain": false, "type": "user", "uuid": "u-" + id, "timestamp": ts,
		"message": resultContent(id, content), "toolUseResult": "Error", "sessionId": "s", "version": "2.1.332"}
}

// blob is the replayed copy of a message: it has no timestamp.
func blob(message obj) map[string]any {
	return obj{"type": "api-request-blob", "hash": "h", "sessionId": "s", "message": message}
}

func toolUse(ts, id, name string, input any) map[string]any {
	return obj{"type": "assistant", "uuid": "a-" + id, "timestamp": ts, "sessionId": "s",
		"message": obj{"role": "assistant", "content": []any{obj{"type": "tool_use", "id": id, "name": name, "input": input}}}}
}

func bashUse(ts, id, cmd string) map[string]any {
	return toolUse(ts, id, "Bash", obj{"command": cmd, "description": "d"})
}

func stopRow(ts, uuid string, content any) map[string]any {
	return obj{"type": "user", "isMeta": true, "uuid": uuid, "timestamp": ts, "sessionId": "s",
		"message": obj{"role": "user", "content": content}}
}

// pdBash is built from parts so a session that reads or greps this file does not see a refusal in it.
const pdBash = "Permission denied for Bash: " + "Pre" + "ToolUse:Bash hook error: "

const cdText = "PreToolUse:Bash hook error: cd is blocked (CLAUDE.md shell rule): cwd persists. Use instead: absolute paths"
const cdKey = "Bash: cd is blocked (CLAUDE.md shell rule): cwd persists"

type digestOut struct {
	Side   string         `json:"side"`
	Since  string         `json:"since"`
	Until  string         `json:"until"`
	Totals map[string]int `json:"totals"`
	Groups map[string]struct {
		Event    string   `json:"event"`
		Total    int      `json:"total"`
		Main     int      `json:"main"`
		Subagent int      `json:"subagent"`
		Workflow int      `json:"workflow"`
		Previous int      `json:"previous"`
		Samples  []string `json:"samples"`
	} `json:"groups"`
	Premise []struct {
		Rule  string `json:"rule"`
		Holds bool   `json:"holds"`
	} `json:"premise"`
	Notes         []string `json:"notes"`
	LedgerRepeats []struct {
		Command  string   `json:"command"`
		Runs     int      `json:"runs"`
		Sessions []string `json:"sessions"`
	} `json:"ledger_repeats"`
	Feedback []struct {
		Kind   string `json:"kind"`
		Total  int    `json:"total"`
		Latest []struct {
			TS   string `json:"ts"`
			Text string `json:"text"`
		} `json:"latest"`
	} `json:"feedback"`
	Lessons []struct {
		Repo  string `json:"repo"`
		Task  string `json:"task"`
		Field string `json:"field"`
		Text  string `json:"text"`
	} `json:"lessons"`
}

func digestRun(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(append([]string{"digest"}, args...), &out, &errb)
	return out.String(), errb.String(), code
}

// digestJSON runs the digest over the fixed window for one side and decodes it.
func digestJSON(t *testing.T, side string, extra ...string) digestOut {
	t.Helper()
	out, errs, code := digestRun(t, append([]string{"--side", side, "--since", winSince, "--until", winUntil, "--json"}, extra...)...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var d digestOut
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	return d
}

func wantGroup(t *testing.T, d digestOut, key string, total, main, sub, wf, prev int) {
	t.Helper()
	g, ok := d.Groups[key]
	if !ok {
		t.Errorf("no group %q in %v", key, d.Groups)
		return
	}
	if got, want := []int{g.Total, g.Main, g.Subagent, g.Workflow, g.Previous}, []int{total, main, sub, wf, prev}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q total/main/subagent/workflow/previous = %v, want %v", key, got, want)
	}
}

func TestDigestRefusalDedupWindowAndKinds(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl",
		refusal("2026-11-15T10:00:00.000Z", "A", cdText),
		blob(resultContent("A", cdText)),                   // no timestamp: skipped
		blob(resultContent("only-blob", cdText)),           // likewise
		refusal(winSince, "B", cdText),                     // since is inside
		refusal(winUntil, "C", cdText),                     // until is outside
		refusal("2026-11-01T10:00:00Z", "D", cdText),       // previous window
		refusal("2026-11-20T10:00:00Z", "E", cdText),       // a later copy of E
		refusal("2026-11-05T10:00:00Z", "F", cdText),       // earliest F is old
		refusal("2026-11-26T02:00:00+03:00", "H", cdText),  // an instant inside the window
		refusal("2026-10-01T00:00:00Z", "too-old", cdText), // before the previous window, in a file written today
		refusal("not a time", "bad-time", cdText),          // skipped
		refusal("2026-11-15T10:00:00Z", "", cdText),        // no id: skipped
	)
	appendFile(t, filepath.Join(e.projectDir("personal"), "s1.jsonl"), "{\"broken\": hook error\n[\"hook error\"]\n")
	e.transcript(t, "personal", "s1/subagents/agent-a1.jsonl",
		refusal("2026-11-18T10:00:00Z", "E", cdText), // earliest E: its file decides the kind
		refusal("2026-11-15T10:00:00Z", "F", cdText),
	)
	e.transcript(t, "personal", "s1/subagents/workflows/wf_1/agent-a2.jsonl", refusal("2026-11-14T10:00:00Z", "G", cdText))

	d := digestJSON(t, "personal")
	wantGroup(t, d, cdKey, 5, 3, 1, 1, 2)
	if d.Totals["refusals"] != 5 || d.Totals["refusals_previous"] != 2 || len(d.Groups) != 1 {
		t.Errorf("totals %v, groups %v", d.Totals, d.Groups)
	}
	want := []string{"skipped in transcripts: 2 rows that are not a JSON object, 3 events without a parseable timestamp (2 of them api-request-blob replays)"}
	if !reflect.DeepEqual(d.Notes, want) {
		t.Errorf("notes %q, want %q", d.Notes, want)
	}
}

// One field of an unexpected type does not drop a row.
func TestDigestOddFieldsDoNotDropRows(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	use := bashUse(ts, "A", "cd /x")
	use["message"].(obj)["content"] = append(use["message"].(obj)["content"].([]any), "stray", obj{"type": 7, "id": 8})
	odd := refusal(ts, "A", cdText)
	odd["isMeta"], odd["uuid"] = "yes", 12
	e.transcript(t, "personal", "s1.jsonl", use, odd)
	d := digestJSON(t, "personal")
	if got := d.Groups[cdKey].Samples; !reflect.DeepEqual(got, []string{"cd /x"}) || len(d.Notes) != 0 {
		t.Errorf("samples %q, notes %q", got, d.Notes)
	}
}

// Rows are counted where events are read; the later pass that fetches commands stops early and counts nothing.
func TestDigestCommandPassCountsNothing(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	appendFile(t, filepath.Join(e.projectDir("personal"), "s1.jsonl"), "{\"broken\": \"tool_use\"\n")
	e.transcript(t, "personal", "s1.jsonl", bashUse(ts, "A", "cd /x"), refusal(ts, "A", cdText))
	d := digestJSON(t, "personal")
	if len(d.Notes) != 0 || !reflect.DeepEqual(d.Groups[cdKey].Samples, []string{"cd /x"}) {
		t.Errorf("notes %q, samples %q", d.Notes, d.Groups[cdKey].Samples)
	}
}

// Notes are part of the header; with no signals stdout stays the one line and the notes go to stderr.
func TestDigestNotesInHeader(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", refusal("never", "A", cdText))
	args := []string{"--side", "personal", "--since", winSince, "--until", winUntil}
	const note = "skipped in transcripts: 0 rows that are not a JSON object, 1 events without a parseable timestamp (0 of them api-request-blob replays)"
	out, errs, code := digestRun(t, args...)
	if want := "no new signals for personal since " + winSince + "\n"; code != 0 || out != want || !strings.Contains(errs, note) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
	e.transcript(t, "personal", "s1.jsonl", refusal("2026-11-15T10:00:00Z", "B", cdText))
	out, errs, code = digestRun(t, args...)
	head, _, _ := strings.Cut(out, "\n\n")
	if code != 0 || !strings.Contains(head, "\nnote: "+note) || !strings.Contains(errs, note) {
		t.Errorf("exit %d, stderr %q, header:\n%s", code, errs, head)
	}
}

// A copy with the same timestamp in two kinds of file counts once, as the main session's call (a forked subagent
// replays its parent's rows).
func TestDigestTimestampTiePrefersMain(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1/subagents/agent-a1.jsonl", refusal("2026-11-15T10:00:00Z", "A", cdText))
	e.transcript(t, "personal", "s1.jsonl", refusal("2026-11-15T10:00:00Z", "A", cdText))
	wantGroup(t, digestJSON(t, "personal"), cdKey, 1, 1, 0, 0, 0)
}

func TestDigestGroupKeyNormalisation(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	long := strings.Repeat("é", 200)
	e.transcript(t, "personal", "s1.jsonl",
		refusal(ts, "1", "<tool_use_error>PreToolUse:Bash hook error: zsh-special token: bare `===`  (zsh\t=word expansion). Quote it</tool_use_error>"),
		refusal(ts, "2", "<tool_use_error>PreToolUse:Bash hook error: zsh-special token: bare `==` (zsh =word expansion). Other tail"),
		refusal(ts, "3", "PreToolUse:Write hook error: [x check]: bad note\nsecond line. more"),
		refusal(ts, "4", "PreToolUse:Bash hook error: "+long),
		// text parts are concatenated without a separator
		refusal(ts, "5", []any{obj{"type": "text", "text": "PreToolUse:Agent hook error: Agent call "}, obj{"type": "text", "text": "blocked: no model"}}),
		refusal(ts, "6", "PreToolUse:mcp__x__query-docs hook error: nope"),
		refusal(ts, "7", "PreToolUse:Bash hook error: see `a. b` now. rest"),
		refusal(ts, "8", "a quoted PreToolUse:<Tool> hook error: from a spec"),     // not a tool name
		refusal(ts, "9", "grep output: PreToolUse:Edit hook error: quoted deeper"), // quoted, not the result itself: not counted
		// a file read showing test source: the prefix sits inside a Go string, the reason is a cut fragment
		// the real DIGEST-LABEL line: a file read showing test source, is_error false, the prefix inside a Go string
		notError(refusal(ts, "10", "\t\trefusal(ts, \"1\", \"PreToolUse:Bash hook error: rare\"),\n\t\tbashUse(ts, \"2\", \"cd /x\"), refusal(ts, \"2\", cdText),\n")),
		// "Permission denied for <Tool>: " opens a refusal anywhere: bare, in a script result's <refused> block (two calls, two
		// refusals), and in a message field
		refusal(ts, "11", pdBash+"bare denied. tail"),
		notError(refusal(ts, "12", "<refused>Tool calls that were refused while this script ran:\n- \"Bash\", refused: \""+pdBash+"nested one.\"\n- \"Bash\", refused: \""+pdBash+"nested two\"</refused>\n")),
		notError(refusal(ts, "13", "{\n  message: \""+pdBash+"in a field\",\n}")),
		// the same refused call twice, in the <refused> block and as [error] in the output: one refusal
		notError(refusal(ts, "14", "<refused>- \"Bash\", refused: \""+pdBash+"listed once.\"</refused>\n<result>s2:\nFAIL exit 1: [error] "+pdBash+"listed once.\n</result>")),
	)
	d := digestJSON(t, "personal")
	want := map[string]int{
		"Bash: zsh-special token: bare `…` (zsh =word expansion)": 2,
		"Write: [x check]: bad note":                              1,
		"Bash: " + strings.Repeat("é", 160):                       1,
		"Agent: Agent call blocked: no model":                     1,
		"mcp__x__query-docs: nope":                                1,
		"Bash: see `…` now":                                       1,
		"Bash: bare denied":                                       1,
		"Bash: nested one":                                        1,
		"Bash: nested two":                                        1,
		"Bash: in a field":                                        1,
		"Bash: listed once":                                       1,
	}
	got := map[string]int{}
	for k, g := range d.Groups {
		got[k] = g.Total
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("groups\n got %v\nwant %v", got, want)
	}
}

func TestDigestStopRows(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	gate := "Stop hook feedback:\n[critique   gate]: run a critique first: now\nmore"
	notMeta := stopRow(ts, "n1", gate)
	delete(notMeta, "isMeta")
	assistant := stopRow(ts, "n2", gate)
	assistant["type"] = "assistant"
	e.transcript(t, "personal", "s1.jsonl",
		stopRow(ts, "1", gate),
		stopRow(ts, "2", []any{obj{"type": "text", "text": gate}, obj{"type": "text", "text": "ignored"}}),
		stopRow("2026-11-02T10:00:00Z", "3", gate), // previous window
		stopRow(ts, "4", "Stop hook feedback:\n"+strings.Repeat("x", 100)),
		stopRow(ts, "5", "He said Stop hook feedback:\nno"),
		notMeta, assistant,
	)
	e.transcript(t, "personal", "s1/subagents/agent-a1.jsonl", stopRow(ts, "1", gate), stopRow(ts, "6", gate))

	d := digestJSON(t, "personal")
	wantGroup(t, d, "Stop: [critique gate]", 3, 2, 1, 0, 1)
	wantGroup(t, d, "Stop: "+strings.Repeat("x", 80), 1, 1, 0, 0, 0)
	if d.Totals["stop"] != 4 || d.Totals["stop_previous"] != 1 || len(d.Groups) != 2 {
		t.Errorf("totals %v, groups %v", d.Totals, d.Groups)
	}
	if d.Groups["Stop: [critique gate]"].Event != "stop" || len(d.Groups["Stop: [critique gate]"].Samples) != 0 {
		t.Errorf("stop group: %+v", d.Groups["Stop: [critique gate]"])
	}
}

func TestDigestStopSkipsInboxDelivery(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	e.transcript(t, "personal", "s1.jsonl",
		stopRow(ts, "1", "Stop hook feedback:\nNew session messages (normal inbox delivery; continue this turn to handle each):\n- [x]"),
		stopRow(ts, "2", "Stop hook feedback:\n[critique gate]: run a critique first"),
	)
	d := digestJSON(t, "personal")
	if d.Totals["stop"] != 1 || len(d.Groups) != 1 {
		t.Errorf("totals %v, groups %v", d.Totals, d.Groups)
	}
}

func TestDigestTextRanksGroupsAndShowsTrend(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	e.transcript(t, "personal", "s1.jsonl",
		refusal(ts, "1", "PreToolUse:Bash hook error: rare"),
		bashUse(ts, "2", "cd /x"), refusal(ts, "2", cdText),
		refusal(ts, "3", cdText),
		refusal("2026-11-01T10:00:00Z", "4", cdText),
		stopRow(ts, "s", "Stop hook feedback:\n[gate]: x"),
	)
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if code != 0 || errs != "" {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, want := range []string{
		"horde digest: side personal\n",
		"window: " + winSince + " .. " + winUntil,
		"totals: premise 0 obsolete of 0, refusals 3, stop 1, ledger repeats 0, feedback 0, lessons 0",
		"## PreToolUse refusals (3, previous window 1)",
		cdKey + "\n  total 2 (main 2, subagent 0, workflow 0), previous 1\n  - cd /x\n",
		"## Stop-hook feedback (1, previous window 0)",
		"Stop: [gate]\n  total 1 (main 1, subagent 0, workflow 0), previous 0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, cdKey) > strings.Index(out, "Bash: rare") {
		t.Error("groups must be ranked by total")
	}
	for _, absent := range []string{"## Premise", "## Ledger", "## Feedback", "## Report"} {
		if strings.Contains(out, absent) {
			t.Errorf("empty section %q printed:\n%s", absent, out)
		}
	}
}

func TestDigestNoNewSignals(t *testing.T) {
	newDigestEnv(t)
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if want := "no new signals for personal since " + winSince + "\n"; code != 0 || errs != "" || out != want {
		t.Errorf("exit %d, stderr %q, stdout %q, want %q", code, errs, out, want)
	}
	if d := digestJSON(t, "personal"); d.Groups == nil || len(d.Groups) != 0 {
		t.Errorf("--json stays JSON with an empty groups object, got %v", d.Groups)
	}
}

func TestDigestPrompt(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", refusal("2026-11-15T10:00:00Z", "A", cdText))
	args := []string{"--side", "personal", "--since", winSince, "--until", winUntil}
	plain, _, _ := digestRun(t, args...)
	out, errs, code := digestRun(t, append(args, "--prompt")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if want := testkit.Read(t, "templates/triage.md") + "---\n" + plain; out != want {
		t.Errorf("--prompt:\n%s\nwant:\n%s", out, want)
	}
	if !strings.HasPrefix(out, "<!-- horde-version: 5 -->\nYou are the triage step of horde's learning loop.") ||
		!strings.Contains(out, "- label: obsolete-rule") || !strings.Contains(out, "must be among your candidates, however few refusals it caused") || !strings.Contains(out, "do not propose loosening it unless a sample shows a harmless form it blocks.\n- evidence:") ||
		!strings.Contains(out, "consider opus for this size") || !strings.Contains(plain, cdKey) {
		t.Errorf("template or digest missing:\n%s", out)
	}
}

func TestDigestUsage(t *testing.T) {
	newDigestEnv(t)
	for _, args := range [][]string{
		{"--side", "both"},
		{"--since", "yesterday"},
		{"--until", "2026-11-26"},
		{"--all", "--since", winSince},
		{"--json", "--prompt"},
		{"--since", winUntil, "--until", winSince},
		{"extra"},
		{"--nope"},
	} {
		if out, errs, code := digestRun(t, args...); code != 64 || out != "" || !strings.Contains(errs, "usage: horde digest") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	if out, _, code := digestRun(t, "-h"); code != 0 || !strings.Contains(out, "--premise-state") {
		t.Errorf("-h: %d %q", code, out)
	}
	var out, errb bytes.Buffer
	if run([]string{"--help"}, &out, &errb); !strings.Contains(out.String(), "horde digest [--side work|personal] [--since T] [--until T] [--all] [--json] [--prompt]\n") {
		t.Errorf("horde usage lacks the digest line:\n%s", out.String())
	}
}
