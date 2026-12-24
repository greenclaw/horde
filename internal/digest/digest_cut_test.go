package digest

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenclaw/horde/internal/testkit"
)

// across is a text whose cut at n runes falls inside a work path, right after "~/wo".
func across(n int) string { return strings.Repeat("q", n-5) + " ~/work/acme/plan.go" }

func wantHidden(t *testing.T, name, out string) {
	t.Helper()
	if strings.Contains(out, "~/wo") || !strings.Contains(out, hiddenText) {
		t.Errorf("%s: want the text hidden, got:\n%s", name, out)
	}
}

// Every source hides a work path before it cuts: a path across the cut limit leaves not even its beginning.
func TestDigestHidesBeforeCut(t *testing.T) {
	const ts = "2026-11-20T10:00:00Z"
	denied := "Permission to use Bash with command x has been denied."
	for name, add := range map[string]func(t *testing.T, e digestEnv) []string{
		"premise output": func(t *testing.T, e digestEnv) []string {
			state := filepath.Join(e.data, "premise.json")
			appendFile(t, state, testkit.JsonLine(t, obj{"results": []any{obj{"rule": "r", "holds": false, "output": across(sampleLen)}}}))
			return []string{"--premise-state", state}
		},
		"ledger command": func(t *testing.T, e digestEnv) []string {
			e.ledger(t, "personal", "s", ts, false, "1", across(sampleLen))
			e.ledger(t, "personal", "s", ts, false, "2", across(sampleLen))
			return nil
		},
		"feedback text": func(t *testing.T, e digestEnv) []string {
			e.feedback(t, ts, "note", "", across(200))
			return nil
		},
		"refusal key": func(t *testing.T, e digestEnv) []string {
			e.transcript(t, "personal", "s.jsonl", refusal(ts, "A", "PreToolUse:Bash hook error: "+across(160)))
			return nil
		},
		"stop key": func(t *testing.T, e digestEnv) []string {
			e.transcript(t, "personal", "s.jsonl", stopRow(ts, "u", "Stop hook feedback:\n"+across(80)))
			return nil
		},
		"denied key, first word": func(t *testing.T, e digestEnv) []string {
			word := strings.Repeat("q", 76) + "~/work/acme/run"
			e.transcript(t, "personal", "s.jsonl", bashUse(ts, "A", word), refusal(ts, "A", denied))
			return nil
		},
		"denied key, subcommand": func(t *testing.T, e digestEnv) []string {
			e.transcript(t, "personal", "s.jsonl", bashUse(ts, "A", "git "+strings.Repeat("q", 76)+"~/work/acme"), refusal(ts, "A", denied))
			return nil
		},
		"sample head": func(t *testing.T, e digestEnv) []string {
			e.transcript(t, "personal", "s.jsonl", bashUse(ts, "A", "ls "+across(sampleLen-3)), refusal(ts, "A", cdText))
			return nil
		},
		"sample of a denied file": func(t *testing.T, e digestEnv) []string {
			e.transcript(t, "personal", "s.jsonl", toolUse(ts, "A", "Write", obj{"file_path": across(sampleLen), "content": "c"}),
				refusal(ts, "A", "Permission to use Write has been denied."))
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDigestEnv(t)
			e.register(t, "personal")
			args := append([]string{"--side", "personal", "--since", winSince, "--until", winUntil}, add(t, e)...)
			out, errs, code := digestRun(t, args...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			wantHidden(t, name, out)
		})
	}
}

// The triage's own cuts: a candidate's row and the reasons of a failed claude -p.
func TestTriageHidesBeforeCut(t *testing.T) {
	for _, field := range []string{"evidence", "fix_class"} {
		c := obj{"label": "friction", "evidence": "e", "fix_class": "f", "confidence": "low"}
		c[field] = across(map[string]int{"evidence": 1500, "fix_class": 300}[field])
		r := newTriageRig(t, "ok", testkit.JsonLine(t, obj{"candidates": []any{c}}))
		if out, code := r.triage(); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if _, texts := r.rows("digest"); strings.Contains(strings.Join(texts, "\n"), "~/wo") {
			t.Errorf("%s: %q", field, texts)
		}
	}
	// "cannot open " is 12 of the 200 characters; "error_x: " is 9
	for name, script := range map[string]string{
		"stderr":        "echo 'cannot open " + across(188) + "' >&2\nexit 1\n",
		"stdout reason": "echo '{\"is_error\":true,\"subtype\":\"error_x\",\"result\":\"" + across(191) + "\"}'\nexit 1\n",
		"result":        "echo '{\"is_error\":true,\"result\":\"" + across(200) + "\"}'\n",
	} {
		r := newTriageRig(t, "ok", "")
		testkit.Executable(t, filepath.Join(r.fake, "claude"), "#!/bin/sh\ncat >/dev/null\n"+script)
		out, _ := r.triage()
		_, texts := r.rows("digest-error")
		wantHidden(t, name, strings.Join(texts, "\n"))
		if strings.Contains(out, "~/wo") {
			t.Errorf("%s log: %s", name, out)
		}
	}
}

// Above clipLimit a text is cut first; masking can then bring the border into reach, and the tail is dropped.
func TestClipLongText(t *testing.T) {
	hide := workPathRe("/h")
	head := "token=" + strings.Repeat("a", clipLimit-20) + " "
	if got := clip(hide, head+"~/work/acme/plan.go", 200); strings.Contains(got, "~/wo") {
		t.Errorf("long: %q", got)
	}
	if got := clip(hide, "start "+strings.Repeat("b ", clipLimit), 7); got != "start b" {
		t.Errorf("long, plain: %q", got)
	}
}

// A secret is masked before the cut too, and in a lesson, which the prompt cap may cut.
func TestDigestMasksBeforeCut(t *testing.T) {
	e := newDigestEnv(t)
	e.register(t, "personal")
	secret := "ghp_" + strings.Repeat("a", 36)
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	e.feedback(t, at, "note", "", strings.Repeat("q", 180)+" "+secret)
	e.report(t, "personal", "T-1", at, obj{"lessons": []any{"used " + secret}})
	out, _, _ := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if strings.Contains(out, "ghp_") {
		t.Errorf("secret in:\n%s", out)
	}
}
