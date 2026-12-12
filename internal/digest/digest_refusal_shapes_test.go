package digest

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// shapes loads transcript rows from testdata. {{P}} stands for the hook event name, so that a session reading the
// file does not see a refusal in it.
func shapes(t *testing.T, name string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(data), "{{P}}", "Pre"+"ToolUse")), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestDigestRefusalShapes(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", shapes(t, "refusal-poll.jsonl")...)
	e.transcript(t, "personal", "s2.jsonl", shapes(t, "refusal-plain.jsonl")...)
	d := digestJSON(t, "personal")

	// the escaped (script result) and the plain form of one refusal are one group; a Poll has no input, so its
	// sample is the script the refused call ran in
	const cd = "Bash: cd is blocked: write <log> by an absolute path"
	wantGroup(t, d, cd, 2, 2, 0, 0, 0)
	const script = "const r = await $`cd /srv/demo`;⏎r"
	if got, want := d.Groups[cd].Samples, []string{"cd /srv/other", script}; !reflect.DeepEqual(got, want) {
		t.Errorf("samples %q, want %q", got, want)
	}
	// the second refused call of one script result has the same script
	if got := d.Groups["Bash: second call blocked too"].Samples; !reflect.DeepEqual(got, []string{script}) {
		t.Errorf("second call: samples %q", got)
	}
	// a call with no command anywhere has no sample
	if got := d.Groups["Write: note is not valid"].Samples; len(got) != 0 {
		t.Errorf("no command: samples %q", got)
	}
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if code != 0 || !strings.Contains(out, "previous 0\n  (no sample)\n") || strings.Contains(out, "{}") || strings.Contains(out, "&lt;") {
		t.Errorf("exit %d, stderr %q:\n%s", code, errs, out)
	}
}

// A command is shown as written: it was never escaped, so what looks like an entity in it is its own text.
func TestDigestSampleFromREPLCode(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	const code = "curl 'x?a=1&copy=2' | grep '&amp;'"
	e.transcript(t, "personal", "s1.jsonl", toolUse(ts, "A", "REPL", obj{"code": code, "description": "d"}), refusal(ts, "A", cdText))
	if got := digestJSON(t, "personal").Groups[cdKey].Samples; !reflect.DeepEqual(got, []string{code}) {
		t.Errorf("samples %q", got)
	}
}

// A Poll's input is never the refused command, whatever it holds.
func TestDigestPollWithInputSampledByScript(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	header := `<event kind="repl-eval" at="x" eval="4">` + "\n<refused>" + pdBash + "cd is blocked</refused>"
	e.transcript(t, "personal", "s1.jsonl",
		toolUse(ts, "R", "REPL", obj{"code": "the script"}), refusal(ts, "R", "(dispatched #4)"),
		toolUse(ts, "P", "Poll", obj{"timeoutMs": 1000}), refusal(ts, "P", header))
	got := digestJSON(t, "personal").Groups["Bash: cd is blocked"].Samples
	if !reflect.DeepEqual(got, []string{"the script"}) {
		t.Errorf("samples %q", got)
	}
}

// A script result quoted in another script result is escaped twice.
func TestDigestTwiceEscapedReason(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	text := func(log string) string {
		return "Pre" + "ToolUse:Bash hook error: write " + log + " by an absolute path"
	}
	e.transcript(t, "personal", "s1.jsonl", refusal(ts, "A", text("<log>")), refusal(ts, "B", text("&amp;lt;log&amp;gt;")))
	wantGroup(t, digestJSON(t, "personal"), "Bash: write <log> by an absolute path", 2, 2, 0, 0, 0)
}
