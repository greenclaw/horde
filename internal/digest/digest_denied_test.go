package digest

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// denied.jsonl holds both kinds in the shapes of real rows (a direct call, a script's inner call), then the same
// words where they are quoted: successful results, a script's outer result, a file read and a later line.
func TestDigestDeniedShapes(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", shapes(t, "denied.jsonl")...)
	d := digestJSON(t, "personal")

	samples := map[string]string{
		"Edit: permission denied":               `{"file_path":"/srv/demo/internal/a.go","new_string":"b","old_string":"a"}`,
		"Bash: permission denied: git checkout": "git -C /srv/demo checkout main",
		"Write: permission denied":              `{"content":"a","file_path":"/srv/demo/x.txt"}`,
		"Bash: permission denied: ls":           "# list⏎FOO=1 ls /srv/demo",
		"Bash: sandbox: echo":                   "echo x > /srv/demo/internal/a.go",
		"Bash: sandbox: agent-deck session":     "agent-deck -p demo session send demo-1 'hi'",
	}
	for key, sample := range samples {
		wantGroup(t, d, key, 1, 1, 0, 0, 0)
		if g := d.Groups[key]; g.Event != "denied" || !reflect.DeepEqual(g.Samples, []string{sample}) {
			t.Errorf("%s: event %q, samples %q, want %q", key, g.Event, g.Samples, sample)
		}
	}
	if len(d.Groups) != len(samples) || d.Totals["denied"] != len(samples) || d.Totals["refusals"] != 0 {
		t.Errorf("totals %v, groups %v", d.Totals, d.Groups)
	}
}

func TestDigestDeniedWindowDedupAndText(t *testing.T) {
	e := newDigestEnv(t)
	denied := func(ts, id string) []map[string]any {
		return []map[string]any{bashUse(ts, id, "git checkout x"),
			refusal(ts, id, "Permission to use Bash with command git checkout x has been denied.")}
	}
	now := denied("2026-11-15T10:00:00Z", "A")
	e.transcript(t, "personal", "s1.jsonl", slices.Concat(now, denied("2026-11-01T10:00:00Z", "B"), denied("2026-11-16T10:00:00Z", "C"))...)
	e.transcript(t, "personal", "s1/subagents/agent-1.jsonl", now...) // a copy of A
	// a hook's refusal that quotes the sandbox's words is one refusal
	e.transcript(t, "personal", "s2.jsonl", bashUse("2026-11-15T10:00:00Z", "H", "ls"),
		refusal("2026-11-15T10:00:00Z", "H", pdBash+"operation not permitted here"))

	d := digestJSON(t, "personal")
	wantGroup(t, d, "Bash: permission denied: git checkout", 2, 2, 0, 0, 1)
	wantGroup(t, d, "Bash: operation not permitted here", 1, 1, 0, 0, 0)
	if d.Totals["denied"] != 2 || d.Totals["denied_previous"] != 1 || d.Totals["refusals"] != 1 {
		t.Errorf("totals %v", d.Totals)
	}
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	for _, want := range []string{"refusals 1, denied 2,", "## Sandbox and permission denials (2, previous window 1)\nBash: permission denied: git checkout\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("exit %d, stderr %q, no %q in:\n%s", code, errs, want, out)
		}
	}
}

// A denial whose call is not in its transcript has no key: it is reported, not counted.
func TestDigestDeniedWithoutItsCall(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", refusal("2026-11-15T10:00:00Z", "A", "Permission to use Bash has been denied."))
	d := digestJSON(t, "personal")
	if len(d.Groups) != 0 || !strings.Contains(strings.Join(d.Notes, "\n"), "skipped 1 denied") {
		t.Errorf("groups %v, notes %q", d.Groups, d.Notes)
	}
}

func TestFirstWords(t *testing.T) {
	for command, want := range map[string]string{
		"ls -a /srv":                      "ls",
		"git status && git reset --hard":  "git status",
		"git -C '/srv/a b' -c k=v commit": "git commit",
		"/usr/bin/git merge HEAD":         "git merge",
		"gh -R o/r pr view 1":             "gh pr",
		"horde send dir file":             "horde send",
		"agent-deck --profile p list":     "agent-deck list",
		"FOO='a b' BAR=1 make install":    "make",
		"# why\nX=1\n(git \\\n  push)":    "git push",
		"head; pwd":                       "head",
		"git":                             "git",
		"":                                "",
	} {
		if got := firstWords(command); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}
