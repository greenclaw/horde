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

	// a script's inner call and a direct call are one group, each sampled by its own command; the same refusals
	// listed again in the Poll and script results are not counted
	const cd = "Bash: cd is blocked: write <log> by an absolute path"
	wantGroup(t, d, cd, 2, 2, 0, 0, 0)
	if got, want := d.Groups[cd].Samples, []string{"cd /srv/other", "cd /srv/demo"}; !reflect.DeepEqual(got, want) {
		t.Errorf("samples %q, want %q", got, want)
	}
	if got := d.Groups["Bash: second call blocked too"].Samples; !reflect.DeepEqual(got, []string{"cd /srv/second"}) {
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

// A refusal counts only on the row of the refused call: the same words printed by a command, or listed again in the
// outer result of the script that made the call, are not one.
func TestDigestQuotedRefusalNotCounted(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", shapes(t, "refusal-quoted.jsonl")...)
	d := digestJSON(t, "personal")
	if d.Totals["refusals"] != 2 {
		t.Errorf("refusals %d, want 2: %v", d.Totals["refusals"], d.Groups)
	}
	wantGroup(t, d, "Bash: rm refused: use trash", 1, 1, 0, 0, 0)
	wantGroup(t, d, "Bash: cd is blocked", 1, 1, 0, 0, 0)
	for key, cmd := range map[string]string{"Bash: rm refused: use trash": "rm -rf /srv/demo", "Bash: cd is blocked": "cd /srv/other"} {
		if g := d.Groups[key]; !reflect.DeepEqual(g.Samples, []string{cmd}) {
			t.Errorf("%s: samples %q", key, g.Samples)
		}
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

// A reason can arrive escaped twice.
func TestDigestTwiceEscapedReason(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	text := func(log string) string {
		return "Pre" + "ToolUse:Bash hook error: write " + log + " by an absolute path"
	}
	e.transcript(t, "personal", "s1.jsonl", refusal(ts, "A", text("<log>")), refusal(ts, "B", text("&amp;lt;log&amp;gt;")))
	wantGroup(t, digestJSON(t, "personal"), "Bash: write <log> by an absolute path", 2, 2, 0, 0, 0)
}
