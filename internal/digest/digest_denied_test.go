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
		"Edit: permission denied":               "/srv/demo/internal/a.go",
		"Bash: permission denied: git checkout": "git -C /srv/demo checkout main",
		"Write: permission denied":              "/srv/demo/x.txt",
		"Bash: permission denied: ls":           "# list⏎FOO=1 ls /srv/demo",
		"Bash: sandbox: echo":                   "echo x > /srv/demo/internal/a.go",
		"Bash: sandbox: agent-deck session":     "agent-deck -p demo session send demo-1 'hi'",
		"Bash: sandbox: ls":                     "ls /srv/demo/locked",
		"Bash: permission denied: cp":           "cp a.go /srv/demo/b.go",
		"Bash: permission denied: printf":       "printf x > '/srv/demo/c.go'",
		"NotebookEdit: permission denied":       "/srv/demo/n.ipynb",
		"Bash: sandbox: agent-deck list":        "agent-deck -p demo list --json",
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
	for _, want := range []string{"refusals 1, denied 2,", "## Permission, sandbox or system denials (2, previous window 1)\nBash: permission denied: git checkout\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("exit %d, stderr %q, no %q in:\n%s", code, errs, want, out)
		}
	}
}

// A denial whose call is not in its transcript is counted under the tool its words or wrapper name; one that names
// none cannot be keyed, and the note says so even when there is nothing else to show.
func TestDigestDeniedWithoutItsCall(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	const file = "File is in a directory that is denied by your permission settings."
	e.transcript(t, "personal", "s1.jsonl", refusal(ts, "A", "Permission to use Bash has been denied."),
		refusal(ts, "B", "Permission denied for Edit: "+file))
	d := digestJSON(t, "personal")
	for _, key := range []string{"Bash: permission denied", "Edit: permission denied"} {
		wantGroup(t, d, key, 1, 1, 0, 0, 0)
	}
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if code != 0 || strings.Count(out, "(no sample)") != 2 {
		t.Errorf("exit %d, stderr %q:\n%s", code, errs, out)
	}

	e = newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", refusal(ts, "A", file), refusal(ts, "B", "Permission to edit /srv/x has been denied."),
		refusal(ts, "C", "ls: /srv: Operation not permitted"))
	out, errs, code = digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if code != 0 || !strings.HasPrefix(out, "no new signals") || !strings.Contains(out, "\nnote: skipped 3 denied results") {
		t.Errorf("exit %d, stderr %q:\n%s", code, errs, out)
	}
}

// A hook's reason can read like a denial's key: the two stay apart, each under its own heading.
func TestDigestDeniedAndRefusedWithOneKey(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	e.transcript(t, "personal", "s1.jsonl",
		toolUse(ts, "A", "Edit", obj{"file_path": "/srv/a"}), refusal(ts, "A", "Pre"+"ToolUse:Edit hook error: permission denied"),
		toolUse(ts, "B", "Edit", obj{"file_path": "/srv/b"}),
		refusal(ts, "B", "File is in a directory that is denied by your permission settings."))
	d := digestJSON(t, "personal")
	for key, event := range map[string]string{"Edit: permission denied": "refusal", "Edit: permission denied (denied)": "denied"} {
		wantGroup(t, d, key, 1, 1, 0, 0, 0)
		if g := d.Groups[key]; g.Event != event || len(g.Samples) != 1 {
			t.Errorf("%s: %+v", key, g)
		}
	}
}

// The sandbox's words count only on a line shaped like a program's own error. The shapes are those of real rows.
func TestSandboxLine(t *testing.T) {
	for line, want := range map[string]bool{
		"failed to get run log: creating cache entry: open /u/.cache/gh/x.zip: operation not permitted": true,
		"export inbox records: export: statedb: attempt to write a readonly database (8)":               true,
		"Error: EPERM: operation not permitted, open '/srv/x'":                                          true,
		"Error: EPERM: operation not permitted, rename '/srv/a' -> '/srv/b'":                            true,
		"Runtime error near line 1: attempt to write a readonly database (8)":                           true,
		"(eval):1: operation not permitted: /srv/My Notes/a.md":                                         true,
		"ls: /srv/x: Operation not permitted":                                                           true,
		"touch: /srv/x: Operation not permitted":                                                        true,
		"horde: mkdir /srv/x: operation not permitted":                                                  true,
		"warning: unable to unlink 'a.go': Operation not permitted":                                     true,
		"open /srv/cache/go-build/ab-a: operation not permitted":                                        true,
		"(eval):1: operation not permitted: /srv/x.md":                                                  true,
		"zsh:1: operation not permitted: out":                                                           true,
		"PermissionError: [Errno 1] Operation not permitted: '/bin/ps'":                                 true,
		"PermissionError: [Errno 1] Operation not permitted":                                            true,
		"Error: statedb: stamp: attempt to write a readonly database (8)":                               true,
		"error connecting to /private/tmp/tmux-501/default (Operation not permitted)":                   true,
		"x: error: no cache file '/var/a' (errno=Operation not permitted)":                              true,
		`  "error": "statedb: attempt to write a readonly database (8)",`:                               true,
		`"message": "open /srv/x: Operation not permitted"`:                                             true,
		`  "note": "statedb: attempt to write a readonly database (8)",`:                                false,
		`  "error": "attempt to write a readonly database (8), then retried",`:                          false,
		"src/a.go:12: return errors.New(\"x: operation not permitted\")":                                false,
		"a.go:12:2: open /srv/x: operation not permitted":                                               false,
		"notes.md-3-ls: /srv: Operation not permitted":                                                  false,
		"    sync_test.go:157: err: unable to create new.go: Operation not permitted":                   false,
		"the sandbox answers operation not permitted":                                                   false,
		"2026-12-01 10:00 write failed with: operation not permitted":                                   false,
		"sandbox: a write outside it fails with operation not permitted, so use a file tool":            false,
		"Binary file x matches operation not permitted":                                                 false,
	} {
		if got := deniedClassOf("Exit code 1\n"+line+"\nmore") == deniedSandbox; got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
}

// deniedClassOf is the class alone.
func deniedClassOf(text string) string {
	class, _ := deniedClass(text)
	return class
}

func TestFirstWords(t *testing.T) {
	for command, want := range map[string]string{
		"X=$(date +%s) && mkdir /srv/x":                      "mkdir",
		"git -C $(git rev-parse --show-toplevel) checkout x": "git checkout",
		"git -C \"$(dirname $(pwd))\" log":                   "git log",
		"git -C `pwd` diff":                                  "git diff",
		"echo $((1+(2))) > f":                                "echo",
		"git --namespace x log":                              "git log",
		"git 2>/dev/null status":                             "git status",
		">out 2>&1 make":                                     "make",
		"agent-deck -g x -p y list":                          "agent-deck list",
		"git -p log main":                                    "git log",
		"\"git\" status":                                     "git status",
		"{ git push; }":                                      "git push",
		"! grep x f":                                         "grep",
		"ls -a /srv":                                         "ls",
		"git status && git reset --hard":                     "git status",
		"git -C '/srv/a b' -c k=v commit":                    "git commit",
		"/usr/bin/git merge HEAD":                            "git merge",
		"gh -R o/r pr view 1":                                "gh pr",
		"horde send dir file":                                "horde send",
		"agent-deck --profile p list":                        "agent-deck list",
		"FOO='a b' BAR=1 make install":                       "make",
		"# why\nX=1\n(git \\\n  push)":                       "git push",
		"head; pwd":                                          "head",
		"git":                                                "git",
		"":                                                   "",
	} {
		if got := firstWords(command); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}

// The note is about the window: a denial that cannot be keyed and is older than since is not mentioned.
func TestDigestDeniedWithoutItsCallBeforeSince(t *testing.T) {
	e := newDigestEnv(t)
	e.transcript(t, "personal", "s1.jsonl", refusal("2026-11-01T10:00:00Z", "A", "Permission to edit /srv/x has been denied."))
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	if code != 0 || errs != "" || out != "no new signals for personal since "+winSince+"\n" {
		t.Errorf("exit %d, stderr %q:\n%s", code, errs, out)
	}
}

// A sample goes to stdout, a model and feedback rows: a denied file call shows its path only, and what reads as a
// secret in a refused or denied command is masked.
func TestDigestSamplesHideSecrets(t *testing.T) {
	e := newDigestEnv(t)
	ts := "2026-11-15T10:00:00Z"
	gh := "gh" + "p_" + strings.Repeat("a", 36)
	const denial = "Permission to use Bash has been denied."
	e.transcript(t, "personal", "s1.jsonl",
		toolUse(ts, "W", "Write", obj{"file_path": "/srv/.env", "content": "PASSWORD=hunter2"}),
		refusal(ts, "W", "File is in a directory that is denied by your permission settings."),
		bashUse(ts, "B", "API_TOKEN=hunter2 curl -H 'Authorization: Bearer hunter2hunter2' https://u:hunter2@h.test "+gh), // gitleaks:allow: fake values the mask must hide
		refusal(ts, "B", denial),
		bashUse(ts, "R", "mytool --password hunter2 --token-file /srv/t; DB_SECRET='hunter2' KEY=$HOME"),
		refusal(ts, "R", cdText))
	out, errs, code := digestRun(t, "--side", "personal", "--since", winSince, "--until", winUntil)
	for _, want := range []string{"- /srv/.env\n", "API_TOKEN=… curl", "Bearer …", "https://u:…@h.test", "--password …", "--token-file /srv/t;", "DB_SECRET=… KEY=$HOME"} {
		if !strings.Contains(out, want) {
			t.Errorf("exit %d, stderr %q, no %q in:\n%s", code, errs, want, out)
		}
	}
	if strings.Contains(out, "hunter2") || strings.Contains(out, gh) {
		t.Errorf("a secret is shown:\n%s", out)
	}
}

// A name in a search pattern has no value: the quote after it ends the pattern, and the command text behind it stays.
func TestMaskSecrets(t *testing.T) {
	for command, want := range map[string]string{
		"grep 'token:' a.go; sed -n '1,5p' b":             "",
		`grep "password=" a.go; echo "x"`:                 "",
		`(rg 'secret:'); echo 'x'`:                        "",
		`grep '"password": "' a.go; echo "x"`:             "",
		`{"pattern":"token:","path":"a.go"}`:              "",
		"grep 'token:' a.go; TOKEN='hunter2'":             "grep 'token:' a.go; TOKEN=…",
		"echo 'a\nb'\n# don't\nTOKEN='hunter2' x":         "echo 'a\nb'\n# don't\nTOKEN=… x",
		"PASSWORD=';hunter2' x":                           "PASSWORD=… x",
		`PASSWORD=" hunter2" x`:                           "PASSWORD=… x",
		`curl -d '{"password": ") hunter2", "a": "b"}'`:   `curl -d '{"password": …, "a": "b"}'`,
		`curl -d "{\"password\": \"hunter2\", \"a\": 1}"`: `curl -d "{\"password\": …, \"a\": 1}"`,
		"bot12345678:" + strings.Repeat("A", 35) + " x":   "bot… x",
		"see https://h.test/a?se=1&sig=hunter2%3D&x=1":    "see https://h.test/a?se=1&sig=…&x=1",
		"https://h.test/a?X-Amz-Signature=hunter2":        "https://h.test/a?X-Amz-Signature=…",
		"the password is hunter2, rotate it":              "the password is …, rotate it",
	} {
		if want == "" {
			want = command
		}
		if got := maskSecrets(command); got != want {
			t.Errorf("maskSecrets(%s) = %s, want %s", command, got, want)
		}
	}
}
